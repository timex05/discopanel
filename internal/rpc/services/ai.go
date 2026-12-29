package services

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/auth"
	"github.com/discohaus/discopanel/pkg/logger"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
)

var _ discopanelv1connect.AIServiceHandler = (*AIService)(nil)

// AIManager is implemented by internal/ai.Manager.
type AIManager interface {
	GetStatusProto(ctx context.Context, user *v1.User) *v1.GetAIStatusResponse
	GetConfigProto(ctx context.Context) *v1.GetAIConfigResponse
	UpdateConfigProto(ctx context.Context, req *v1.UpdateAIConfigRequest) (*v1.GetAIConfigResponse, error)
	TestConnectionProto(ctx context.Context, req *v1.TestAIConnectionRequest) *v1.TestAIConnectionResponse
	ListModelsProto(ctx context.Context, req *v1.ListAIModelsRequest) ([]*v1.AIModelInfo, error)
	ListToolsProto(ctx context.Context, user *v1.User, authHeader, remoteAddr string) ([]*v1.AIToolInfo, error)
	ListConversationsProto(ctx context.Context, user *v1.User) ([]*v1.AIConversationSummary, error)
	GetConversationProto(ctx context.Context, user *v1.User, convID string) (*v1.GetAIConversationResponse, error)
	DeleteConversationProto(ctx context.Context, user *v1.User, convID string) error
	ClearConversationsProto(ctx context.Context, user *v1.User) (int32, error)
	StreamSendMessageProto(ctx context.Context, authHeader, remoteAddr string, req *v1.SendAIMessageRequest, send func(*v1.AIChatEvent) error) error
	StreamResolveApprovalsProto(ctx context.Context, authHeader, remoteAddr string, req *v1.ResolveAIToolApprovalsRequest, send func(*v1.AIChatEvent) error) error
}

// AIService exposes DiscoAI status, global admin settings, conversations, and streaming chat over ConnectRPC.
type AIService struct {
	manager AIManager
	log     *logger.Logger
}

func NewAIService(manager AIManager, log *logger.Logger) *AIService {
	return &AIService{
		manager: manager,
		log:     log,
	}
}

func (s *AIService) GetAIStatus(ctx context.Context, _ *connect.Request[v1.GetAIStatusRequest]) (*connect.Response[v1.GetAIStatusResponse], error) {
	user := auth.GetUserFromContext(ctx)
	return connect.NewResponse(s.manager.GetStatusProto(ctx, user)), nil
}

func (s *AIService) GetAIConfig(ctx context.Context, _ *connect.Request[v1.GetAIConfigRequest]) (*connect.Response[v1.GetAIConfigResponse], error) {
	return connect.NewResponse(s.manager.GetConfigProto(ctx)), nil
}

func (s *AIService) UpdateAIConfig(ctx context.Context, req *connect.Request[v1.UpdateAIConfigRequest]) (*connect.Response[v1.UpdateAIConfigResponse], error) {
	cfg, err := s.manager.UpdateConfigProto(ctx, req.Msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return connect.NewResponse(&v1.UpdateAIConfigResponse{Config: cfg}), nil
}

func (s *AIService) TestAIConnection(ctx context.Context, req *connect.Request[v1.TestAIConnectionRequest]) (*connect.Response[v1.TestAIConnectionResponse], error) {
	return connect.NewResponse(s.manager.TestConnectionProto(ctx, req.Msg)), nil
}

func (s *AIService) ListAIModels(ctx context.Context, req *connect.Request[v1.ListAIModelsRequest]) (*connect.Response[v1.ListAIModelsResponse], error) {
	models, err := s.manager.ListModelsProto(ctx, req.Msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewResponse(&v1.ListAIModelsResponse{Models: models}), nil
}

func (s *AIService) ListAITools(ctx context.Context, req *connect.Request[v1.ListAIToolsRequest]) (*connect.Response[v1.ListAIToolsResponse], error) {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}

	tools, err := s.manager.ListToolsProto(ctx, user, req.Header().Get("Authorization"), req.Peer().Addr)
	if err != nil {
		if s.log != nil {
			s.log.Error("Failed to list DiscoAI tools: %v", err)
		}
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to list AI tools"))
	}
	return connect.NewResponse(&v1.ListAIToolsResponse{Tools: tools}), nil
}

func (s *AIService) ListConversations(ctx context.Context, _ *connect.Request[v1.ListAIConversationsRequest]) (*connect.Response[v1.ListAIConversationsResponse], error) {
	user := auth.GetUserFromContext(ctx)
	convs, err := s.manager.ListConversationsProto(ctx, user)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListAIConversationsResponse{Conversations: convs}), nil
}

func (s *AIService) GetConversation(ctx context.Context, req *connect.Request[v1.GetAIConversationRequest]) (*connect.Response[v1.GetAIConversationResponse], error) {
	user := auth.GetUserFromContext(ctx)
	resp, err := s.manager.GetConversationProto(ctx, user, req.Msg.ConversationId)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (s *AIService) DeleteConversation(ctx context.Context, req *connect.Request[v1.DeleteAIConversationRequest]) (*connect.Response[v1.DeleteAIConversationResponse], error) {
	user := auth.GetUserFromContext(ctx)
	if err := s.manager.DeleteConversationProto(ctx, user, req.Msg.ConversationId); err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.DeleteAIConversationResponse{}), nil
}

func (s *AIService) ClearConversations(ctx context.Context, _ *connect.Request[v1.ClearAIConversationsRequest]) (*connect.Response[v1.ClearAIConversationsResponse], error) {
	user := auth.GetUserFromContext(ctx)
	deleted, err := s.manager.ClearConversationsProto(ctx, user)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ClearAIConversationsResponse{DeletedCount: deleted}), nil
}

// SendMessage streams a DiscoAI chat turn over ConnectRPC server streaming.
// Unary interceptors skip streams, so StreamSendMessageProto enforces auth and AI Read RBAC directly.
func (s *AIService) SendMessage(ctx context.Context, req *connect.Request[v1.SendAIMessageRequest], stream *connect.ServerStream[v1.AIChatEvent]) error {
	stream.ResponseHeader().Set("X-Accel-Buffering", "no")
	return s.manager.StreamSendMessageProto(ctx, req.Header().Get("Authorization"), req.Peer().Addr, req.Msg, stream.Send)
}

// ResolveToolApprovals validates server-tracked approvals and streams the continuation turn.
func (s *AIService) ResolveToolApprovals(ctx context.Context, req *connect.Request[v1.ResolveAIToolApprovalsRequest], stream *connect.ServerStream[v1.AIChatEvent]) error {
	stream.ResponseHeader().Set("X-Accel-Buffering", "no")
	return s.manager.StreamResolveApprovalsProto(ctx, req.Header().Get("Authorization"), req.Peer().Addr, req.Msg, stream.Send)
}
