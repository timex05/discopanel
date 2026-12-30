package services

import (
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/auth"
	"github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestServerSparklines(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "sparklines.db")
	cfg.Database.AutoMigrate = true
	store, err := db.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	for role, id := range map[string]string{"scoped": "one", "global": "*"} {
		if err := enforcer.SetPermissionsForRole(role, []*v1.Permission{{
			Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS,
			Action:   optionsv1.ActionType_ACTION_TYPE_READ,
			ObjectId: id,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &ServerService{store: store, enforcer: enforcer}
	ctx := auth.WithUser(t.Context(), &v1.User{Roles: []string{"scoped"}})
	now := time.Now().UTC()
	for _, id := range []string{"one", "two"} {
		if err := store.CreateServer(ctx, &v1.Server{Id: id, Name: id}); err != nil {
			t.Fatal(err)
		}
		for _, age := range []time.Duration{time.Minute, 2 * time.Hour, 3 * time.Minute, -time.Minute} {
			sample := &v1.MetricsSample{ServerId: id, Timestamp: timestamppb.New(now.Add(-age)), Tps: age.Minutes()}
			if id == "two" {
				sample.Tps += 10
			}
			if err := store.CreateMetricsSample(ctx, sample); err != nil {
				t.Fatal(err)
			}
		}
	}
	req := connect.NewRequest(&v1.GetServerSparklinesRequest{ServerIds: []string{"one", "two", "one", "unknown"}})
	if _, err := svc.GetServerSparklines(t.Context(), req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("missing user: %v", err)
	}
	resp, err := svc.GetServerSparklines(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	points := resp.Msg.Series["one"].GetPoints()
	if len(resp.Msg.Series) != 1 || len(points) != 2 || points[0].Tps != 3 || points[1].Tps != 1 || points[1].OffsetMs-points[0].OffsetMs != 120000 {
		t.Fatalf("unexpected series %v", resp.Msg.Series)
	}

	global := auth.WithUser(t.Context(), &v1.User{Roles: []string{"global"}})
	resp, err = svc.GetServerSparklines(global, req)
	if err != nil {
		t.Fatal(err)
	}
	second := resp.Msg.Series["two"].GetPoints()
	if len(resp.Msg.Series) != 2 || len(second) != 2 || second[0].Tps != 13 || second[1].Tps != 11 {
		t.Fatalf("unexpected batch %v", resp.Msg.Series)
	}
	oversized := connect.NewRequest(&v1.GetServerSparklinesRequest{ServerIds: make([]string, 129)})
	if _, err := svc.GetServerSparklines(global, oversized); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("oversized request: %v", err)
	}
}
