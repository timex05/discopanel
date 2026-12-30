package rpc

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/discohaus/discopanel/internal/rpc/services"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestServerListCompression(t *testing.T) {
	s := testRig(t)
	token := seedUser(t, s, "owner", "admin")
	service := services.NewServerService(s.store, nil, nil, s.config, nil, nil, s.authManager, s.enforcer, nil, nil, nil, nil, nil, nil, nil, s.log)
	_, handler := discopanelv1connect.NewServerServiceHandler(service, s.handlerOptions()...)
	list := func(accept, encoding string, count int) int {
		t.Helper()
		req := httptest.NewRequest("POST", discopanelv1connect.ServerServiceListServersProcedure, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept-Encoding", accept)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if got := w.Header().Get("Content-Encoding"); w.Code != 200 || got != encoding {
			t.Fatalf("HTTP %d, encoding %q, want 200 and %q", w.Code, got, encoding)
		}
		size := w.Body.Len()
		var body io.Reader = w.Body
		if encoding == "gzip" {
			reader, err := gzip.NewReader(w.Body)
			must(t, err)
			defer reader.Close()
			body = reader
		}
		data, err := io.ReadAll(body)
		must(t, err)
		var res v1.ListServersResponse
		must(t, protojson.Unmarshal(data, &res))
		if len(res.Servers) != count {
			t.Fatalf("got %d servers, want %d", len(res.Servers), count)
		}
		return size
	}
	list("gzip", "", 0)
	must(t, s.store.CreateServer(t.Context(), &v1.Server{Id: "one", Name: "Survival", Description: strings.Repeat("World ", 250)}))
	if list("gzip, deflate, br", "gzip", 1) >= list("identity", "", 1) {
		t.Fatal("compressed server list was not smaller")
	}
}

func TestCompressedRequestRejected(t *testing.T) {
	s := testRig(t)
	service := services.NewServerService(s.store, nil, nil, s.config, nil, nil, s.authManager, s.enforcer, nil, nil, nil, nil, nil, nil, nil, s.log)
	_, handler := discopanelv1connect.NewServerServiceHandler(service, s.handlerOptions()...)

	var compressed bytes.Buffer
	gw := gzip.NewWriter(&compressed)
	_, err := gw.Write(bytes.Repeat([]byte("a"), 200*1024))
	must(t, err)
	must(t, gw.Close())

	req := httptest.NewRequest("POST", discopanelv1connect.ServerServiceListServersProcedure, bytes.NewReader(compressed.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Connect-Protocol-Version", "1")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusNotImplemented {
		t.Fatalf("HTTP %d %q, want %d (unimplemented)", w.Code, w.Body.String(), http.StatusNotImplemented)
	}
}

func TestSparklinesIsPollingProcedure(t *testing.T) {
	s := &Server{}
	if !s.isPollingProcedure(discopanelv1connect.ServerServiceGetServerSparklinesProcedure) {
		t.Fatal("GetServerSparklines should be in pollingProcedures")
	}
}
