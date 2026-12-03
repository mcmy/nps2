package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/beego/beego/v2/core/admin"
	beego "github.com/beego/beego/v2/server/web"
)

type monitorTestCheck struct{ err error }

func (c monitorTestCheck) Check() error { return c.err }

func TestMonitoringHealthCheckAndMetrics(t *testing.T) {
	old := admin.AdminCheckList
	admin.AdminCheckList = map[string]admin.HealthChecker{
		"a-ready":  monitorTestCheck{},
		"b-broken": monitorTestCheck{errors.New("<offline>")},
	}
	t.Cleanup(func() { admin.AdminCheckList = old })
	handler := monitorHandler()

	for _, tc := range []struct {
		path, contentType, body string
	}{
		{"/healthcheck", "text/html", "<td>error</td><td>b-broken</td><td>&lt;offline&gt;</td>"},
		{"/healthcheck?json=true", "application/json", ""},
		{"/metrics", "text/plain", "go_goroutines"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.contentType) {
			t.Fatalf("%s: status = %d, type = %q", tc.path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Body.String(), tc.body) {
			t.Fatalf("%s: response missing %q", tc.path, tc.body)
		}
		if tc.contentType == "application/json" {
			var rows []monitorHealthRow
			want := []monitorHealthRow{{"success", "a-ready", "OK"}, {"error", "b-broken", "&lt;offline&gt;"}}
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || !reflect.DeepEqual(rows, want) {
				t.Fatalf("%s: JSON health rows = %#v (%v), want %#v", tc.path, rows, err, want)
			}
		}
	}
}

func TestMonitoringWritesHeapProfile(t *testing.T) {
	t.Chdir(t.TempDir())
	path, err := writeMonitorProfile(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(profile) < 2 || profile[0] != 0x1f || profile[1] != 0x8b {
		t.Fatalf("profile %s is not a gzip stream", path)
	}
}

func TestMonitoringDiagnostics(t *testing.T) {
	previousApp := beego.BeeApp
	t.Cleanup(func() { beego.BeeApp = previousApp })
	beego.BeeApp = beego.NewHttpSever()
	beego.Handler("/monitor-route-test", http.NotFoundHandler())
	handler := monitorHandler()

	for _, tc := range []struct {
		path, contentType, body string
	}{
		{"/qps", "text/html", "<h1>QPS</h1>"},
		{"/listconf?command=conf", "text/html", "EnableAdmin:"},
		{"/listconf?command=router", "text/html", "/monitor-route-test"},
		{"/listconf?command=filter", "text/html", "/captcha/*"},
		{"/task", "text/html", "<h1>Tasks</h1>"},
		{"/prof?command=gc+summary&format=json", "application/json", `"Content":`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.contentType) ||
				!strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("status = %d, type = %q, body = %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
			}
		})
	}
}
