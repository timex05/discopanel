package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	storage "github.com/discohaus/discopanel/internal/db"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"
)

const (
	approvalStatusPending   = "pending"
	approvalStatusApproved  = "approved"
	approvalStatusRejected  = "rejected"
	approvalStatusExpired   = "expired"
	approvalStatusCancelled = "cancelled"
)

var (
	ErrConversationNotFound = errors.New("conversation not found")
	ErrApprovalInvalid      = errors.New("one or more tool approvals are invalid, expired, or already resolved")
)

// ConversationStore manages per-user persisted conversations, messages, and server-tracked approvals in SQLite.
type ConversationStore struct {
	mu    sync.Mutex
	store *storage.Store
	now   func() time.Time
}

// NewConversationStore constructs a ConversationStore backed by store.
func NewConversationStore(store *storage.Store) *ConversationStore {
	return &ConversationStore{
		store: store,
		now:   time.Now,
	}
}

func makeConversationTitle(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "New chat"
	}
	cleaned := strings.Join(fields, " ")
	runes := []rune(cleaned)
	if len(runes) > 56 {
		return string(runes[:56]) + "…"
	}
	return cleaned
}

// CreateConversation creates a new conversation for userID and prunes oldest rows past maxPerUser.
func (cs *ConversationStore) CreateConversation(ctx context.Context, userID, firstPrompt string, maxPerUser int) (*v1.AIConversation, error) {
	if cs == nil || cs.store == nil {
		return nil, errors.New("conversation store is not initialized")
	}
	now := cs.now().UTC()
	conv := &v1.AIConversation{
		Id:        uuid.NewString(),
		UserId:    userID,
		Title:     makeConversationTitle(firstPrompt),
		CreatedAt: timestamppb.New(now),
		UpdatedAt: timestamppb.New(now),
	}
	if err := cs.store.CreateAIConversation(ctx, conv); err != nil {
		return nil, fmt.Errorf("failed to create conversation: %w", err)
	}
	if maxPerUser > 0 {
		_ = cs.pruneOldConversations(ctx, userID, maxPerUser)
	}
	return conv, nil
}

func (cs *ConversationStore) pruneOldConversations(ctx context.Context, userID string, maxPerUser int) error {
	convs, err := cs.store.ListUserAIConversations(ctx, userID)
	if err != nil || len(convs) <= maxPerUser {
		return err
	}
	for _, old := range convs[maxPerUser:] {
		_ = cs.store.DeleteAIConversation(ctx, old.Id)
	}
	return nil
}

// GetOwnedConversation loads a conversation only if it belongs to userID.
func (cs *ConversationStore) GetOwnedConversation(ctx context.Context, userID, convID string) (*v1.AIConversation, error) {
	if cs == nil || cs.store == nil {
		return nil, errors.New("conversation store is not initialized")
	}
	conv, err := cs.store.GetUserAIConversation(ctx, convID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrConversationNotFound
		}
		return nil, err
	}
	return conv, nil
}

// ListConversations returns all conversations owned by userID with active pending approval counts.
func (cs *ConversationStore) ListConversations(ctx context.Context, userID string) ([]*v1.AIConversationSummary, error) {
	if cs == nil || cs.store == nil {
		return nil, errors.New("conversation store is not initialized")
	}
	convs, err := cs.store.ListUserAIConversations(ctx, userID)
	if err != nil {
		return nil, err
	}
	now := cs.now().UTC()
	out := make([]*v1.AIConversationSummary, 0, len(convs))
	for _, c := range convs {
		pending, _ := cs.store.ListPendingAIToolApprovals(ctx, c.Id, userID, approvalStatusPending)
		activeCount := int32(0)
		for _, p := range pending {
			if p.ExpiresAt != nil && p.ExpiresAt.AsTime().After(now) {
				activeCount++
			}
		}
		out = append(out, &v1.AIConversationSummary{
			Id:                   c.Id,
			Title:                c.Title,
			CreatedAt:            c.CreatedAt,
			UpdatedAt:            c.UpdatedAt,
			PendingApprovalCount: activeCount,
		})
	}
	return out, nil
}

// GetConversationDetail returns one user-owned conversation, its messages, and non-expired pending approvals.
func (cs *ConversationStore) GetConversationDetail(ctx context.Context, userID, convID string) (*v1.GetAIConversationResponse, error) {
	conv, err := cs.GetOwnedConversation(ctx, userID, convID)
	if err != nil {
		return nil, err
	}
	// Expire any stale approvals before returning state so the UI and history stay consistent.
	if err := cs.ExpireStaleApprovals(ctx, userID, convID); err != nil {
		return nil, err
	}
	msgs, err := cs.store.ListAIConversationMessages(ctx, convID, userID)
	if err != nil {
		return nil, err
	}
	pending, err := cs.store.ListPendingAIToolApprovals(ctx, convID, userID, approvalStatusPending)
	if err != nil {
		return nil, err
	}

	protoMsgs := make([]*v1.AIConversationMessage, 0, len(msgs))
	for _, m := range msgs {
		protoMsgs = append(protoMsgs, storedToProtoMessage(m))
	}
	protoPending := make([]*v1.PendingAIToolApproval, 0, len(pending))
	for _, p := range pending {
		protoPending = append(protoPending, storedToProtoApproval(p))
	}

	return &v1.GetAIConversationResponse{
		Conversation: &v1.AIConversationSummary{
			Id:                   conv.Id,
			Title:                conv.Title,
			CreatedAt:            conv.CreatedAt,
			UpdatedAt:            conv.UpdatedAt,
			PendingApprovalCount: int32(len(protoPending)),
		},
		Messages:         protoMsgs,
		PendingApprovals: protoPending,
	}, nil
}

// DeleteConversation deletes a single conversation owned by userID.
func (cs *ConversationStore) DeleteConversation(ctx context.Context, userID, convID string) error {
	if _, err := cs.GetOwnedConversation(ctx, userID, convID); err != nil {
		return err
	}
	return cs.store.DeleteAIConversation(ctx, convID)
}

// ClearConversations deletes all conversations owned by userID and returns the number deleted.
func (cs *ConversationStore) ClearConversations(ctx context.Context, userID string) (int32, error) {
	if cs == nil || cs.store == nil {
		return 0, errors.New("conversation store is not initialized")
	}
	convs, err := cs.store.ListUserAIConversations(ctx, userID)
	if err != nil {
		return 0, err
	}
	for _, c := range convs {
		if err := cs.store.DeleteAIConversation(ctx, c.Id); err != nil {
			return 0, err
		}
	}
	return int32(len(convs)), nil
}

// AppendMessage inserts a message at the next sequence number and touches the conversation timestamp.
func (cs *ConversationStore) AppendMessage(ctx context.Context, msg *v1.AIMessage) error {
	if cs == nil || cs.store == nil {
		return errors.New("conversation store is not initialized")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()

	now := cs.now().UTC()
	if msg.Id == "" {
		msg.Id = uuid.NewString()
	}
	if msg.CreatedAt == nil {
		msg.CreatedAt = timestamppb.New(now)
	}

	return cs.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Write first so SQLite acquires the write lock honoring _busy_timeout
		// instead of upgrading a DEFERRED read transaction (which fails immediately with SQLITE_BUSY).
		if err := tx.Model(&v1.AIConversation{}).
			Where("id = ? AND user_id = ?", msg.ConversationId, msg.UserId).
			Update("updated_at", now).Error; err != nil {
			return err
		}
		var maxSeq int32
		if err := tx.Model(&v1.AIMessage{}).
			Where("conversation_id = ?", msg.ConversationId).
			Select("COALESCE(MAX(seq), 0)").
			Scan(&maxSeq).Error; err != nil {
			return err
		}
		msg.Seq = maxSeq + 1
		return tx.Create(msg).Error
	})
}

// LoadWireMessages returns the provider-neutral message history for convID in sequence order.
func (cs *ConversationStore) LoadWireMessages(ctx context.Context, userID, convID string) ([]Message, error) {
	rows, err := cs.store.ListAIConversationMessages(ctx, convID, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		msg := Message{
			Role:       r.Role,
			Content:    r.Content,
			Thinking:   r.Thinking,
			ToolCallID: r.ToolCallId,
			ToolName:   r.ToolName,
			IsError:    r.IsError,
		}
		if r.ToolCallsJson != "" {
			var tcs []ToolCall
			if err := json.Unmarshal([]byte(r.ToolCallsJson), &tcs); err == nil {
				msg.ToolCalls = tcs
			}
		}
		out = append(out, msg)
	}
	return out, nil
}

// PendingApprovalSpec describes one server-tracked approval to create for a paused step.
type PendingApprovalSpec struct {
	CallID        string
	Name          string
	Title         string
	ArgumentsJSON string
	Capability    string
	Destructive   bool
}

// CreatePendingApprovals persists pending approval records bound to (userID, convID, assistantMsgID).
func (cs *ConversationStore) CreatePendingApprovals(
	ctx context.Context,
	userID, convID, assistantMsgID string,
	specs []PendingApprovalSpec,
	ttl time.Duration,
) ([]*v1.AIToolApproval, error) {
	if ttl <= 0 {
		ttl = DefaultApprovalTTL
	}
	now := cs.now().UTC()
	expiresAt := now.Add(ttl)

	records := make([]*v1.AIToolApproval, 0, len(specs))
	for _, sp := range specs {
		args := strings.TrimSpace(sp.ArgumentsJSON)
		if args == "" || !json.Valid([]byte(args)) {
			args = "{}"
		}
		records = append(records, &v1.AIToolApproval{
			Id:                 uuid.NewString(),
			ConversationId:     convID,
			UserId:             userID,
			AssistantMessageId: assistantMsgID,
			ToolCallId:         sp.CallID,
			ToolName:           sp.Name,
			ToolTitle:          sp.Title,
			ArgumentsJson:      args,
			Capability:         sp.Capability,
			Destructive:        sp.Destructive,
			Status:             approvalStatusPending,
			ExpiresAt:          timestamppb.New(expiresAt),
			CreatedAt:          timestamppb.New(now),
		})
	}
	if err := cs.store.CreateAIToolApproval(ctx, records...); err != nil {
		return nil, fmt.Errorf("failed to persist tool approvals: %w", err)
	}
	return records, nil
}

// ExpireStaleApprovals transitions any expired pending approvals to "expired" and appends
// matching tool error results so the conversation never contains orphaned tool_calls.
func (cs *ConversationStore) ExpireStaleApprovals(ctx context.Context, userID, convID string) error {
	pending, err := cs.store.ListPendingAIToolApprovals(ctx, convID, userID, approvalStatusPending)
	if err != nil || len(pending) == 0 {
		return err
	}
	now := cs.now().UTC()
	var expired []*v1.AIToolApproval
	for _, p := range pending {
		if p.ExpiresAt != nil && !p.ExpiresAt.AsTime().After(now) {
			expired = append(expired, p)
		}
	}
	if len(expired) == 0 {
		return nil
	}
	return cs.closeApprovalsWithToolResult(ctx, userID, convID, expired, approvalStatusExpired, "Tool approval expired before confirmation.")
}

// CancelPendingApprovals cancels all still-pending approvals in convID and records synthetic
// tool cancellation results so a subsequent user prompt starts with valid message pairing.
func (cs *ConversationStore) CancelPendingApprovals(ctx context.Context, userID, convID, reason string) error {
	pending, err := cs.store.ListPendingAIToolApprovals(ctx, convID, userID, approvalStatusPending)
	if err != nil || len(pending) == 0 {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		reason = "Tool approval was cancelled because the user started a new message."
	}
	return cs.closeApprovalsWithToolResult(ctx, userID, convID, pending, approvalStatusCancelled, reason)
}

func (cs *ConversationStore) closeApprovalsWithToolResult(
	ctx context.Context,
	userID, convID string,
	approvals []*v1.AIToolApproval,
	nextStatus, reason string,
) error {
	now := cs.now().UTC()
	for _, a := range approvals {
		if err := cs.store.DB().WithContext(ctx).Model(&v1.AIToolApproval{}).
			Where("id = ? AND user_id = ? AND status = ?", a.Id, userID, approvalStatusPending).
			Updates(map[string]any{
				"status":      nextStatus,
				"resolved_at": now,
			}).Error; err != nil {
			return err
		}
		if err := cs.AppendMessage(ctx, &v1.AIMessage{
			ConversationId: convID,
			UserId:         userID,
			Role:           "tool",
			Content:        reason,
			ToolCallId:     a.ToolCallId,
			ToolName:       a.ToolName,
			ToolTitle:      a.ToolTitle,
			IsError:        true,
		}); err != nil {
			return err
		}
	}
	return nil
}

// ResolvedApproval pairs a validated database approval row with the user's decision.
type ResolvedApproval struct {
	Record   *v1.AIToolApproval
	Approved bool
}

// ClaimApprovals atomically validates and transitions the requested pending approvals for (userID, convID).
// Returns the claimed approvals plus any remaining pending approvals in the same conversation.
func (cs *ConversationStore) ClaimApprovals(
	ctx context.Context,
	userID, convID string,
	decisions []*v1.AIToolApprovalDecision,
) (claimed []ResolvedApproval, remaining []*v1.AIToolApproval, err error) {
	if len(decisions) == 0 {
		return nil, nil, ErrApprovalInvalid
	}
	if err := cs.ExpireStaleApprovals(ctx, userID, convID); err != nil {
		return nil, nil, err
	}

	now := cs.now().UTC()
	cs.mu.Lock()
	defer cs.mu.Unlock()

	err = cs.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Write first to avoid SQLite DEFERRED read-to-write upgrade SQLITE_BUSY errors.
		if err := tx.Model(&v1.AIConversation{}).
			Where("id = ? AND user_id = ?", convID, userID).
			Update("updated_at", now).Error; err != nil {
			return err
		}
		var pending []*v1.AIToolApproval
		if err := tx.Where("conversation_id = ? AND user_id = ? AND status = ?", convID, userID, approvalStatusPending).
			Order("created_at ASC").
			Find(&pending).Error; err != nil {
			return err
		}
		byID := make(map[string]*v1.AIToolApproval, len(pending))
		for _, p := range pending {
			byID[p.Id] = p
		}

		seen := make(map[string]bool, len(decisions))
		for _, d := range decisions {
			if d == nil || strings.TrimSpace(d.ApprovalId) == "" || seen[d.ApprovalId] {
				return ErrApprovalInvalid
			}
			seen[d.ApprovalId] = true
			rec, ok := byID[d.ApprovalId]
			if !ok {
				return ErrApprovalInvalid
			}
			if rec.ExpiresAt != nil && !rec.ExpiresAt.AsTime().After(now) {
				return ErrApprovalInvalid
			}
			nextStatus := approvalStatusRejected
			if d.Approved {
				nextStatus = approvalStatusApproved
			}
			res := tx.Model(&v1.AIToolApproval{}).
				Where("id = ? AND user_id = ? AND conversation_id = ? AND status = ?", rec.Id, userID, convID, approvalStatusPending).
				Updates(map[string]any{
					"status":      nextStatus,
					"resolved_at": now,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrApprovalInvalid
			}
			rec.Status = nextStatus
			rec.ResolvedAt = timestamppb.New(now)
			claimed = append(claimed, ResolvedApproval{Record: rec, Approved: d.Approved})
		}

		for _, p := range pending {
			if !seen[p.Id] {
				remaining = append(remaining, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return claimed, remaining, nil
}

// ListPendingApprovals returns currently pending, non-expired approvals for convID.
func (cs *ConversationStore) ListPendingApprovals(ctx context.Context, userID, convID string) ([]*v1.AIToolApproval, error) {
	if err := cs.ExpireStaleApprovals(ctx, userID, convID); err != nil {
		return nil, err
	}
	return cs.store.ListPendingAIToolApprovals(ctx, convID, userID, approvalStatusPending)
}

func storedToProtoMessage(m *v1.AIMessage) *v1.AIConversationMessage {
	out := &v1.AIConversationMessage{
		Id:         m.Id,
		Seq:        m.Seq,
		Role:       m.Role,
		Content:    m.Content,
		Thinking:   m.Thinking,
		ThinkingMs: m.ThinkingMs,
		ToolCallId: m.ToolCallId,
		ToolName:   m.ToolName,
		ToolTitle:  m.ToolTitle,
		IsError:    m.IsError,
		DurationMs: m.DurationMs,
		Error:      m.Error,
		CreatedAt:  m.CreatedAt,
	}
	if m.ToolCallsJson != "" {
		var tcs []ToolCall
		if err := json.Unmarshal([]byte(m.ToolCallsJson), &tcs); err == nil {
			out.ToolCalls = make([]*v1.AIToolCall, 0, len(tcs))
			for _, tc := range tcs {
				out.ToolCalls = append(out.ToolCalls, &v1.AIToolCall{
					Id:               tc.ID,
					Name:             tc.Name,
					ArgumentsJson:    string(tc.Arguments),
					ExtraContentJson: string(tc.ExtraContent),
				})
			}
		}
	}
	return out
}

func storedToProtoApproval(a *v1.AIToolApproval) *v1.PendingAIToolApproval {
	return &v1.PendingAIToolApproval{
		ApprovalId:    a.Id,
		CallId:        a.ToolCallId,
		Name:          a.ToolName,
		Title:         a.ToolTitle,
		ArgumentsJson: a.ArgumentsJson,
		Capability:    a.Capability,
		Destructive:   a.Destructive,
		ExpiresAt:     a.ExpiresAt,
	}
}
