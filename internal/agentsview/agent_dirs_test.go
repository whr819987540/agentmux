package agentsview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetAgentDirsDecodesOnlyAgentDirsAndCaches(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/settings" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"agent_dirs":{"claude":["/a/projects"],"antigravity-cli":["/p/acc4"]},"auth_token":"av-secret"}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	now := time.Unix(1000, 0)
	c.nowFn = func() time.Time { return now }

	want := map[string][]string{"claude": {"/a/projects"}, "antigravity-cli": {"/p/acc4"}}
	for i := 0; i < 2; i++ {
		got, err := c.GetAgentDirs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("dirs = %v, want %v", got, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("settings fetched %d times within the TTL, want 1", calls.Load())
	}
	now = now.Add(agentDirsTTL + time.Second)
	if _, err := c.GetAgentDirs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("settings fetched %d times after the TTL, want 2", calls.Load())
	}
	var _ AgentDirsReader = c
}

func TestGetAgentDirsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL, "tok").GetAgentDirs(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
