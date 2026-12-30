package services

import (
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestListServerFavicons(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server-icon.png")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("icon")
	svc := new(ServerService)
	server := &v1.Server{Id: "one", DataPath: dir}
	req := &v1.ListServersRequest{CacheFavicons: true}
	list := func() *v1.ListServersResponse {
		res := &v1.ListServersResponse{}
		svc.listFavicon(server, req, res)
		return res
	}
	req.KnownFavicons = list().FaviconVersions
	if server.Favicon == "" || req.KnownFavicons["one"] == "" {
		t.Fatal("missing initial icon or version")
	}
	if list().FaviconVersions["one"] != req.KnownFavicons["one"] || server.Favicon != "" {
		t.Fatal("unchanged icon was sent again")
	}
	req.CacheFavicons = false
	if list().FaviconVersions != nil || server.Favicon == "" {
		t.Fatal("legacy client did not receive icon")
	}
	req.CacheFavicons = true
	write("changed")
	if list().FaviconVersions["one"] == req.KnownFavicons["one"] || server.Favicon == "" {
		t.Fatal("updated icon omitted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if list().FaviconVersions != nil || server.Favicon != "" {
		t.Fatal("deleted icon retained")
	}
}
