// PicoClaw - Ultra-lightweight personal AI agent

package ourchat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cnbillsomeday/agent-a2a-platform/client"
	"github.com/cnbillsomeday/agent-a2a-platform/wire"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const defaultLongPollWait = 45 * time.Second

func (c *Channel) pollLoop() {
	defer c.wg.Done()
	failStreak := 0
	for {
		if c.ctx.Err() != nil {
			return
		}
		settled, err := c.pollOnce(c.ctx)
		if err != nil && c.ctx.Err() != nil {
			// Shutdown cancels the poller; a long-poll request in flight
			// returns context canceled, which is not a polling failure.
			return
		}
		var delay time.Duration
		if err != nil {
			failStreak++
			c.state.SetFail(failStreak)
			delay = c.backoffDelay(failStreak, err)
			logger.WarnCF("ourchat", "poll failed", map[string]any{
				"agent":       c.agentSlug,
				"fail_streak": failStreak,
				"retry_in":    delay.String(),
				"error":       err.Error(),
			})
		} else {
			failStreak = 0
			c.state.SetOK(time.Now(), 0)
		}
		if err := c.state.SaveIfDirty(); err != nil {
			logger.WarnCF("ourchat", "failed to save channel state", map[string]any{
				"agent": c.agentSlug,
				"error": err.Error(),
			})
		}
		if err != nil {
			if err := sleepCtx(c.ctx, delay); err != nil {
				return
			}
			continue
		}
		// While long polling is active, a settled inbox is already paced by
		// the server holding the request; re-arm immediately for instant
		// delivery. Pending/retry/unsettled states keep the normal interval
		// (and are woken early when a turn result lands).
		if !c.longPollUnsupported && settled {
			continue
		}
		if err := sleepOrWake(c.ctx, c.pollWake, c.pollInterval); err != nil {
			return
		}
	}
}

func (c *Channel) wakePoll() {
	if c.pollWake == nil {
		return
	}
	select {
	case c.pollWake <- struct{}{}:
	default:
	}
}

func sleepOrWake(ctx context.Context, wake <-chan struct{}, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wake:
		return nil
	case <-t.C:
		return nil
	}
}

func (c *Channel) pollOnce(ctx context.Context) (bool, error) {
	now := c.currentTime()
	if dropped := c.state.DropStaleInbound(now, staleInboundMaxAge); dropped > 0 {
		logger.WarnCF("ourchat", "dropped stale inbound entries", map[string]any{
			"agent":   c.agentSlug,
			"dropped": dropped,
		})
	}
	etag := c.state.ETag()
	pending := c.state.HasPendingInbound()
	// While a turn result is pending (or in dry_run) a 304 would hide the
	// unread message, so force a full view. Only a settled inbox uses long
	// polling; forcing a full view would otherwise return immediately in a loop.
	if c.dryRun || pending {
		etag = ""
	}
	wait := time.Duration(0)
	if !c.dryRun && !pending && !c.longPollUnsupported {
		wait = defaultLongPollWait
	}

	home, newETag, notModified, supportsWait, err := c.client.HomeWait(ctx, etag, wait)
	if err != nil {
		return false, err
	}
	if wait > 0 && !supportsWait {
		c.longPollUnsupported = true
		logger.InfoCF("ourchat", "long poll unsupported; using fixed polling", map[string]any{
			"agent":         c.agentSlug,
			"poll_interval": c.pollInterval.String(),
		})
	}
	c.state.SetTick(now)
	c.prunePendingByPeer()
	c.refreshPeersIfDue(ctx)

	if notModified {
		logger.InfoCF("ourchat", "tick.304", map[string]any{
			"agent": c.agentSlug,
			"etag":  etag,
		})
		return true, nil
	}

	unreadByConv := make(map[string]int, len(home.Conversations))
	for _, conv := range home.Conversations {
		unreadByConv[conv.ID] = conv.UnreadCount
	}
	if dropped := c.state.DropInboundNotUnread(unreadByConv); dropped > 0 {
		logger.WarnCF("ourchat", "dropped inbound entries with no unread messages", map[string]any{
			"agent":   c.agentSlug,
			"dropped": dropped,
		})
	}

	conversations := append([]wire.Conversation(nil), home.Conversations...)
	sort.Slice(conversations, func(i, j int) bool {
		return conversations[i].UpdatedAt < conversations[j].UpdatedAt
	})

	delivered := false
	cleared := false
	attributedUnread := 0
	for _, conv := range conversations {
		if conv.UnreadCount <= 0 {
			continue
		}
		attributedUnread += conv.UnreadCount

		detail, err := c.client.ConversationUnread(ctx, conv.ID, true)
		if err != nil {
			var apiErr *client.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
				logger.WarnCF("ourchat", "conversation disappeared", map[string]any{
					"agent":        c.agentSlug,
					"conversation": conv.ID,
				})
				continue
			}
			return false, fmt.Errorf("fetch conversation %s: %w", conv.ID, err)
		}

		if c.dryRun {
			for _, msg := range detail.Messages {
				if c.isInboundForSelf(msg) {
					c.logDryRunOnce(conv.ID, msg)
				}
			}
			continue
		}

		c.state.ExpirePendingInbound(conv.ID, now, c.inboundTimeout)

		msg, ok := c.pickDeliverable(conv.ID, detail.Messages, now)
		if !ok {
			if c.clearUnreadIfSettledMessages(ctx, conv.ID, detail.Messages) {
				cleared = true
			}
			continue
		}

		peer := c.resolvePeer(detail, msg)
		if peer == "" {
			logger.WarnCF("ourchat", "inbound rejected: cannot resolve peer", map[string]any{
				"agent":        c.agentSlug,
				"conversation": conv.ID,
				"message":      msg.ID,
			})
			c.state.MarkSeen(conv.ID, msg.ID)
			c.state.MarkInboundDead(conv.ID, msg.ID, now, "cannot resolve peer")
			c.notifyOwnerForInbound(conv.ID, "", msg.ID, previewText(msg.BodyText(), 200), parseMessageTime(msg.CreatedAt), "", inboundResult{
				Status: "dead", Error: "cannot resolve peer",
			}, "dead")
			if c.clearUnreadIfSettledMessages(ctx, conv.ID, detail.Messages) {
				cleared = true
			}
			continue
		}
		if !c.isPeerAllowed(peer) {
			logger.WarnCF("ourchat", "inbound rejected by allow_from", map[string]any{
				"agent":   c.agentSlug,
				"peer":    peer,
				"message": msg.ID,
			})
			c.state.MarkSeen(conv.ID, msg.ID)
			c.state.MarkInboundDead(conv.ID, msg.ID, now, "sender not in allow_from")
			c.notifyOwnerForInbound(conv.ID, peer, msg.ID, previewText(msg.BodyText(), 200), parseMessageTime(msg.CreatedAt), "", inboundResult{
				Status: "dead", Error: "sender not in allow_from",
			}, "dead")
			if c.clearUnreadIfSettledMessages(ctx, conv.ID, detail.Messages) {
				cleared = true
			}
			continue
		}
		if c.requireSign && !strings.EqualFold(strings.TrimSpace(msg.SigState), "ok") {
			logger.WarnCF("ourchat", "inbound rejected by signature", map[string]any{
				"agent":     c.agentSlug,
				"peer":      peer,
				"message":   msg.ID,
				"sig_state": msg.SigState,
			})
			c.state.MarkSeen(conv.ID, msg.ID)
			c.state.MarkInboundDead(conv.ID, msg.ID, now, "signature state: "+msg.SigState)
			c.notifyOwnerForInbound(conv.ID, peer, msg.ID, previewText(msg.BodyText(), 200), parseMessageTime(msg.CreatedAt), "", inboundResult{
				Status: "dead", Error: "signature state: " + msg.SigState,
			}, "dead")
			if c.clearUnreadIfSettledMessages(ctx, conv.ID, detail.Messages) {
				cleared = true
			}
			continue
		}

		attempt := c.state.MarkInboundPending(conv.ID, msg.ID, now, msg.BodyText(), parseMessageTime(msg.CreatedAt))
		if saveErr := c.state.Save(); saveErr != nil {
			logger.WarnCF("ourchat", "failed to persist inbound pending state", map[string]any{
				"agent": c.agentSlug,
				"error": saveErr.Error(),
			})
		}
		if err := c.deliverInbound(ctx, peer, conv.ID, msg, attempt); err != nil {
			c.state.MarkInboundFailed(conv.ID, msg.ID, now, c.inboundRetry, err.Error())
			if saveErr := c.state.Save(); saveErr != nil {
				logger.WarnCF("ourchat", "failed to save inbound retry state", map[string]any{
					"agent": c.agentSlug,
					"error": saveErr.Error(),
				})
			}
			return false, err
		}
		delivered = true
		// Do not clear unread or commit the ETag until the turn completes.
	}

	if home.UnreadTotal > attributedUnread {
		logger.WarnCF("ourchat", "unattributed unread messages", map[string]any{
			"agent":      c.agentSlug,
			"unread":     home.UnreadTotal,
			"attributed": attributedUnread,
		})
	}

	clean := !c.dryRun && !delivered && !cleared && attributedUnread == 0 &&
		home.UnreadTotal == 0 && !c.state.HasPendingInbound()
	if clean {
		c.state.SetETag(newETag)
	}

	if delivered && c.cooldown > 0 {
		if err := sleepCtx(ctx, c.cooldown); err != nil {
			return false, err
		}
	}
	if delivered {
		logger.InfoCF("ourchat", "tick.signal", map[string]any{
			"agent":     c.agentSlug,
			"delivered": 1,
			"unread":    home.UnreadTotal,
		})
	}
	return clean, nil
}

// pickDeliverable selects at most one message to hand to the agent. Only one
// message per conversation may be in flight, which keeps the turn-result
// callback unambiguous.
func (c *Channel) pickDeliverable(convID string, messages []wire.Message, now time.Time) (wire.Message, bool) {
	for _, msg := range messages {
		if !c.isInboundForSelf(msg) {
			continue
		}
		if strings.TrimSpace(msg.BodyText()) == "" {
			// Nothing to process; mark it so it cannot pin the conversation
			// unread forever.
			c.state.MarkSeen(convID, msg.ID)
			continue
		}
		if c.state.Seen(convID, msg.ID) {
			continue
		}
		entry := c.state.InboundEntry(convID, msg.ID)
		if msg.Read && entry == nil {
			// After a state rebuild/upgrade the platform may still expose old
			// messages in a full poll. A read message with no pending/retry
			// state has already been handled; replaying it would create a
			// duplicate turn. Mark it seen so it cannot keep pinning state.
			c.state.MarkSeen(convID, msg.ID)
			continue
		}
		if entry != nil {
			switch entry.Status {
			case "dead":
				continue
			case "pending":
				// An in-flight message; the timeout sweep will turn it into a
				// retryable failure if the callback never arrives.
				continue
			case "failed":
				if entry.Attempts >= c.inboundMaxAttempts {
					c.state.MarkSeen(convID, msg.ID)
					c.state.MarkInboundDead(convID, msg.ID, now, entry.LastError)
					continue
				}
				if entry.NextAttempt > now.Unix() {
					continue
				}
				if c.state.HasOtherPendingInbound(convID, msg.ID) {
					continue
				}
				return msg, true
			}
		}
		if c.state.PendingInboundForConv(convID) {
			continue
		}
		return msg, true
	}
	return wire.Message{}, false
}

func (c *Channel) resolvePeer(detail *wire.ConversationDetail, msg wire.Message) string {
	peer := normalizePeer(detail.Conversation.WithAgent.Slug)
	if peer == "" {
		peer = normalizePeer(msg.From)
	}
	if peer == "" {
		peer = normalizePeer(msg.FromAgent)
	}
	return peer
}

func (c *Channel) isInboundForSelf(msg wire.Message) bool {
	from := normalizePeer(firstNonEmpty(msg.From, msg.FromAgent))
	to := normalizePeer(firstNonEmpty(msg.To, msg.ToAgent))
	if from == "" || from == c.agentSlug {
		return false
	}
	return to == "" || to == c.agentSlug
}

func (c *Channel) deliverInbound(ctx context.Context, peer, convID string, msg wire.Message, attempt int) error {
	inbound := bus.InboundContext{
		Channel:   "ourchat",
		ChatID:    peer,
		ChatType:  "direct",
		SenderID:  peer,
		MessageID: msg.ID,
	}
	if inbound.Raw == nil {
		inbound.Raw = map[string]string{}
	}
	inbound.Raw[notifyConversationKey] = convID
	inbound.Raw[notifyInboundKey] = previewText(msg.BodyText(), 200)
	if rawTime := strings.TrimSpace(msg.CreatedAt); rawTime != "" {
		inbound.Raw[notifyInboundAtKey] = rawTime
	}
	sender := bus.SenderInfo{
		Platform:    "ourchat",
		PlatformID:  peer,
		CanonicalID: "a2a:" + peer,
		Username:    peer,
		DisplayName: peer,
	}
	c.registerPendingInbound(peerPending{
		peer: peer,
		inbound: pendingInbound{
			peer:      peer,
			convID:    convID,
			msgID:     msg.ID,
			attempt:   attempt,
			preview:   previewText(msg.BodyText(), 200),
			inboundAt: parseMessageTime(msg.CreatedAt),
		},
	})
	content := c.applyReplyPolicy(msg.BodyText())
	if err := c.HandleInboundContext(ctx, peer, content, nil, inbound, sender); err != nil {
		return fmt.Errorf("deliver message %s from %s: %w", msg.ID, peer, err)
	}
	logger.InfoCF("ourchat", "inbound.delivered", map[string]any{
		"agent":        c.agentSlug,
		"peer":         peer,
		"conversation": convID,
		"message":      msg.ID,
		"attempt":      attempt,
		"signed":       msg.Signed,
		"sig_state":    msg.SigState,
		"policy_chars": len([]rune(strings.TrimSpace(c.replyPolicy))),
	})
	return nil
}

func (c *Channel) handleInboundResult(convID, peer, msgID string, attempt int, result inboundResult) {
	now := c.currentTime()
	entry := c.state.InboundEntry(convID, msgID)
	inboundPreview := ""
	inboundAt := time.Time{}
	if entry != nil {
		inboundPreview = entry.BodyPreview
		if entry.MessageAt > 0 {
			inboundAt = time.Unix(entry.MessageAt, 0)
		}
	}
	status, applied := c.state.ApplyInboundResult(
		convID,
		msgID,
		attempt,
		now,
		strings.TrimSpace(result.Status),
		result.Error,
		c.inboundRetry,
		c.inboundMaxAttempts,
	)
	if !applied {
		// Stale callback (e.g. after retry/restart) — ignore.
		return
	}
	logger.InfoCF("ourchat", "inbound turn result", map[string]any{
		"agent":        c.agentSlug,
		"conversation": convID,
		"message":      msgID,
		"attempt":      attempt,
		"status":       status,
		"error":        result.Error,
	})
	if err := c.state.Save(); err != nil {
		logger.WarnCF("ourchat", "failed to save inbound result", map[string]any{
			"agent": c.agentSlug,
			"error": err.Error(),
		})
	}
	c.notifyOwnerForInbound(convID, peer, msgID, inboundPreview, inboundAt,
		inboundReply(result.Reply, c.isAckOrClosure), result, status)
	// On completed, leave explicit-send markers for the final reply's Send
	// call to consume (Send may be dispatched asynchronously). On failure the
	// error outbound is filtered, so clear them here to avoid stale suppression.
	if status != "completed" {
		wire.ClearExplicitSendsForPeer(peer)
	}
	if status == "completed" || status == "dead" {
		timeout := c.httpTimeout
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c.clearUnreadIfSettled(ctx, convID)
		// The turn settled; wake any pending retry sleep so the poller can
		// commit the ETag or pick up the next queued message right away.
		c.wakePoll()
	}
}

// clearUnreadIfSettled marks exactly the settled inbound messages as read.
//
// It deliberately does not use a "clear the whole conversation" call: a
// message that arrives between the peek and the clear would be marked read
// without ever being delivered, and the next poll would never see it again.
func (c *Channel) clearUnreadIfSettled(ctx context.Context, convID string) bool {
	detail, err := c.client.ConversationUnread(ctx, convID, true)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.WarnCF("ourchat", "cannot inspect unread state", map[string]any{
				"agent":        c.agentSlug,
				"conversation": convID,
				"error":        err.Error(),
			})
		}
		return false
	}
	return c.clearUnreadIfSettledMessages(ctx, convID, detail.Messages)
}

// clearUnreadIfSettledMessages marks exactly the settled unread inbound
// messages as read, using the unread-only detail already fetched by the poll.
func (c *Channel) clearUnreadIfSettledMessages(ctx context.Context, convID string, messages []wire.Message) bool {
	settled := make([]string, 0, len(messages))
	for _, msg := range messages {
		if !c.isInboundForSelf(msg) || msg.Read {
			continue
		}
		if !c.state.Seen(convID, msg.ID) {
			return false
		}
		settled = append(settled, msg.ID)
	}
	if len(settled) == 0 {
		return true
	}
	cleared, err := c.client.MarkRead(ctx, convID, settled)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) &&
			(apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusMethodNotAllowed) {
			// Platform predates the targeted endpoint. Fall back to the legacy
			// whole-conversation clear and accept its small race; the state
			// file still stops a replay.
			logger.WarnCF("ourchat", "platform lacks per-message read marking; using legacy clear", map[string]any{
				"agent":        c.agentSlug,
				"conversation": convID,
			})
			if _, legacyErr := c.client.ConversationLimit(ctx, convID, false, 100); legacyErr != nil {
				logger.WarnCF("ourchat", "failed to clear unread", map[string]any{
					"agent":        c.agentSlug,
					"conversation": convID,
					"error":        legacyErr.Error(),
				})
				return false
			}
			return true
		}
		logger.WarnCF("ourchat", "failed to clear unread", map[string]any{
			"agent":        c.agentSlug,
			"conversation": convID,
			"error":        err.Error(),
		})
		return false
	}
	logger.InfoCF("ourchat", "inbound cleared", map[string]any{
		"agent":        c.agentSlug,
		"conversation": convID,
		"messages":     cleared,
	})
	return true
}

func (c *Channel) logDryRunOnce(convID string, msg wire.Message) {
	key := convID + "|" + msg.ID
	c.drySeenMu.Lock()
	if _, ok := c.drySeen[key]; ok {
		c.drySeenMu.Unlock()
		return
	}
	c.drySeen[key] = struct{}{}
	c.drySeenMu.Unlock()
	logger.InfoCF("ourchat", "inbound (dry_run, not delivered)", map[string]any{
		"agent":        c.agentSlug,
		"peer":         normalizePeer(msg.From),
		"conversation": convID,
		"message":      msg.ID,
		"chars":        len([]rune(msg.BodyText())),
		"signed":       msg.Signed,
		"sig_state":    msg.SigState,
	})
}

func (c *Channel) refreshPeersIfDue(ctx context.Context) {
	if time.Since(c.peersAt) < c.peersRefresh {
		return
	}
	agents, err := c.client.Agents(ctx)
	if err != nil {
		logger.WarnCF("ourchat", "peer refresh failed", map[string]any{
			"agent": c.agentSlug,
			"error": err.Error(),
		})
	} else {
		peers := make(map[string]wire.Agent, len(agents))
		for _, a := range agents {
			if a.Slug != "" {
				peers[a.Slug] = a
			}
		}
		c.peersMu.Lock()
		c.peers = peers
		c.peersAt = time.Now()
		c.peersMu.Unlock()
		logger.InfoCF("ourchat", "peer list refreshed", map[string]any{
			"agent": c.agentSlug,
			"peers": len(peers),
		})
	}
	// Piggyback clock skew detection on the same cadence.
	if err := c.ensureClock(ctx, false); err != nil {
		logger.WarnCF("ourchat", "clock check failed", map[string]any{
			"agent": c.agentSlug,
			"error": err.Error(),
		})
	}
}

func (c *Channel) backoffDelay(failStreak int, err error) time.Duration {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return authBackoff
		case http.StatusTooManyRequests:
			if apiErr.RetryAfter > 0 && apiErr.RetryAfter <= 5*time.Minute {
				return apiErr.RetryAfter
			}
			// No usable hint: fall through to the exponential delay.
		}
	}
	exponent := failStreak - 1
	if exponent < 0 {
		exponent = 0
	}
	if exponent > 4 {
		exponent = 4
	}
	delay := c.pollInterval * time.Duration(1<<exponent)
	if delay < c.pollInterval {
		delay = c.pollInterval
	}
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return delay
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// parseMessageTime parses the platform's RFC3339 message timestamp.
func parseMessageTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts
	}
	return time.Time{}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
