package websession

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/beego/beego/v2/server/web/session"
)

func TestReleasedStoreCannotRecreateDeletedFile(t *testing.T) {
	name, err := FileProviderName()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(name, &session.ManagerConfig{ProviderConfig: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	provider := manager.GetProvider()
	ctx := t.Context()
	for _, rotate := range []bool{false, true} {
		sid := "original-session"
		store, err := provider.SessionRead(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if rotate {
			store, err = provider.SessionRegenerate(ctx, sid, "rotated-session")
			if err != nil {
				t.Fatal(err)
			}
			sid = store.SessionID(ctx)
		}
		if err := store.Set(ctx, "auth", true); err != nil {
			t.Fatal(err)
		}
		if err := provider.SessionDestroy(ctx, sid); err != nil {
			t.Fatal(err)
		}
		store.SessionRelease(ctx, httptest.NewRecorder())
		exists, err := provider.SessionExist(ctx, sid)
		if err != nil || exists {
			t.Fatalf("session was recreated after deletion, rotated=%t, exists=%t, err=%v", rotate, exists, err)
		}
	}
}

func TestFileRequestsHoldLockUntilHandlerReturns(t *testing.T) {
	for _, mode := range []string{"cookie", "header", "query"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &session.ManagerConfig{
				CookieName:              "test-session",
				EnableSidInHTTPHeader:   mode == "header",
				SessionNameInHTTPHeader: "Test-Session",
				EnableSidInURLQuery:     mode == "query",
			}
			firstEntered := make(chan struct{})
			releaseFirst := make(chan struct{})
			secondEntered := make(chan struct{})
			handler := ProtectFileRequests(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/first" {
					close(firstEntered)
					<-releaseFirst
				} else {
					close(secondEntered)
				}
			}), cfg)
			request := func(path string) *http.Request {
				if mode == "query" {
					path += "?test-session=session-id"
				}
				r := httptest.NewRequest(http.MethodGet, path, nil)
				switch mode {
				case "cookie":
					r.AddCookie(&http.Cookie{Name: cfg.CookieName, Value: "session-id"})
				case "header":
					r.Header.Set(cfg.SessionNameInHTTPHeader, "session-id")
				}
				return r
			}
			firstDone := make(chan struct{})
			go func() {
				handler.ServeHTTP(httptest.NewRecorder(), request("/first"))
				close(firstDone)
			}()
			<-firstEntered

			secondStarted := make(chan struct{})
			secondDone := make(chan struct{})
			go func() {
				close(secondStarted)
				handler.ServeHTTP(httptest.NewRecorder(), request("/second"))
				close(secondDone)
			}()
			<-secondStarted
			select {
			case <-secondEntered:
				t.Error("request with the same session entered before the first handler returned")
			case <-time.After(20 * time.Millisecond):
			}
			close(releaseFirst)
			<-firstDone
			<-secondDone
		})
	}
}
