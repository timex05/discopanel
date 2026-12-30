package services

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// GetServerSparklines applies the same object grants as ListServers before reading history.
func (s *ServerService) GetServerSparklines(ctx context.Context, req *connect.Request[v1.GetServerSparklinesRequest]) (*connect.Response[v1.GetServerSparklinesResponse], error) {
	if len(req.Msg.ServerIds) > 128 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request at most 128 servers per batch"))
	}
	requested := make([]*v1.Server, len(req.Msg.ServerIds))
	for i, id := range req.Msg.ServerIds {
		requested[i] = &v1.Server{Id: id}
	}
	readable, err := s.readableServers(ctx, requested)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(readable))
	for i, server := range readable {
		ids[i] = server.Id
	}
	series, err := s.store.ServerSparklines(ctx, ids, time.Now())
	if err != nil {
		s.log.Error("Failed to load server sparklines: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load server sparklines"))
	}
	return connect.NewResponse(&v1.GetServerSparklinesResponse{Series: series}), nil
}
