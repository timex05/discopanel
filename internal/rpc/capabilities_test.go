package rpc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	api "github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
)

func TestPublicCapabilities(t *testing.T) {
	t.Setenv("APP_VERSION", "3.1.0")
	s := testRig(t)
	mux := http.NewServeMux()
	s.registerServices(mux, s.handlerOptions())
	req := httptest.NewRequest(http.MethodPost, "/discopanel.v1.SupportService/GetCapabilities", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("discovery returned %d: %s", w.Code, w.Body)
	}
	var result struct {
		SchemaVersion        int
		SupportedApiVersions []int
		Capabilities         []string
		Version              string
	}
	dec := json.NewDecoder(w.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Version != "3.1.0" || result.SchemaVersion != 1 || !slices.Contains(result.SupportedApiVersions, 1) {
		t.Fatalf("unexpected contract: %+v", result)
	}
	if !slices.IsSorted(result.Capabilities) {
		t.Fatal("unstable capability order")
	}
	for _, path := range []string{api.ServerServiceRestoreBackupProcedure, api.AuthServiceGetAuthStatusProcedure, api.SupportServiceGetVersionStatusProcedure} {
		if !slices.Contains(result.Capabilities, path) {
			t.Errorf("missing %s", path)
		}
	}
	for _, path := range result.Capabilities {
		if _, pattern := mux.Handler(httptest.NewRequest(http.MethodPost, path, nil)); pattern == "" {
			t.Errorf("unmounted service: %s", path)
		}
		if !strings.HasPrefix(path, "/discopanel.v1.") {
			t.Errorf("unexpected service: %s", path)
		}
	}

	ts := httptest.NewServer(mux)
	defer ts.Close()
	_, err := api.NewSupportServiceClient(ts.Client(), ts.URL).GetVersionStatus(t.Context(), connect.NewRequest(&v1.GetVersionStatusRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("version status must still require login: %v", err)
	}
}
