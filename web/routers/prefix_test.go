package routers

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/webbase"
)

func TestManagementPrefix(t *testing.T) {
	repoPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	oldPath := common.ConfPath
	common.ConfPath = repoPath
	t.Cleanup(func() { common.ConfPath = oldPath })
	setPrefixTestConfig(t, "open_captcha", "true")
	setPrefixTestConfig(t, "web_username", "admin")
	setPrefixTestConfig(t, "web_password", "password")

	for _, tc := range []struct {
		config string
		prefix string
	}{
		{"/", ""},
		{"/nps/", "/nps"},
		{"/ops%20panel/", "/ops%20panel"},
		{"/控制台/ops%2520panel", "/%E6%8E%A7%E5%88%B6%E5%8F%B0/ops%2520panel"},
		{"/ops/index.html", "/ops/index.html"},
		{"/static/app/ops&copy", "/static/app/ops&copy"},
	} {
		t.Run(tc.config, func(t *testing.T) {
			handler := prefixedManagementHandler(t, tc.config)
			get := func(suffix string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tc.prefix+suffix, nil))
				return response
			}

			home := get("/")
			if home.Code != http.StatusOK {
				t.Fatalf("management shell returned %d", home.Code)
			}
			htmlBase := html.EscapeString(tc.prefix)
			for _, expected := range []string{
				`name="nps-base-url" content="` + htmlBase + `"`,
				`href="` + htmlBase + `/static/img/nps.svg"`,
				`href="` + htmlBase + `/static/app/assets/app.css?v=`,
				`component-url="` + htmlBase + `/static/app/assets/app.js?v=`,
				`renderer-url="` + htmlBase + `/static/app/assets/client.js?v=`,
			} {
				if !strings.Contains(home.Body.String(), expected) {
					t.Errorf("management shell is missing %q", expected)
				}
			}
			for _, asset := range []struct{ path, contentType string }{
				{"/static/app/assets/app.js?v=test", "javascript"},
				{"/static/app/assets/client.js?v=test", "javascript"},
				{"/static/app/assets/index.js", "javascript"},
				{"/static/app/assets/app.css?v=test", "text/css"},
				{"/static/img/nps.svg", "image/svg+xml"},
			} {
				response := get(asset.path)
				contentType := response.Header().Get("Content-Type")
				if response.Code != http.StatusOK || !strings.Contains(contentType, asset.contentType) {
					t.Errorf("GET %s returned %d with Content-Type %q", asset.path, response.Code, contentType)
				}
			}

			response := get("/management/meta")
			var meta struct {
				Routes  map[string]string `json:"routes"`
				Captcha struct {
					URL string `json:"url"`
				} `json:"captcha"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &meta); response.Code != http.StatusOK || err != nil {
				t.Fatalf("management metadata returned %d: %s", response.Code, response.Body)
			}
			for name, suffix := range map[string]string{
				"meta":    "/management/meta",
				"session": "/login/verify",
				"logout":  "/login/out",
			} {
				if got := meta.Routes[name]; got != tc.prefix+suffix {
					t.Errorf("management route %q = %q, want %q", name, got, tc.prefix+suffix)
				}
			}
			captchaSuffix, ok := strings.CutPrefix(meta.Captcha.URL, tc.prefix)
			if !ok || !strings.HasPrefix(captchaSuffix, "/captcha/") {
				t.Fatalf("management metadata published captcha URL %q", meta.Captcha.URL)
			}
			captcha := get(captchaSuffix)
			if captcha.Code != http.StatusOK || !bytes.HasPrefix(captcha.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
				t.Errorf("captcha URL returned %d without a PNG image", captcha.Code)
			}
			for _, route := range []string{"/client/list", "/login/out"} {
				redirect := get(route)
				if location := redirect.Header().Get("Location"); redirect.Code != http.StatusFound || location != tc.prefix+"/login/index" {
					t.Errorf("GET %s returned %d with Location %q", route, redirect.Code, location)
				}
			}
		})
	}
}

func TestInitRejectsInvalidManagementPrefix(t *testing.T) {
	setPrefixTestConfig(t, "web_base_url", "/ops%2Fpanel")
	if err := Init(); err == nil || !strings.Contains(err.Error(), "web_base_url") {
		t.Fatalf("Init() returned %v for an invalid web_base_url", err)
	}
}

func prefixedManagementHandler(t *testing.T, prefix string) http.Handler {
	t.Helper()
	oldApp, oldConfig, oldSessions := beego.BeeApp, beego.BConfig, beego.GlobalSessions
	oldURL, old404 := webbase.URL, beego.ErrorMaps["404"]
	t.Cleanup(func() {
		beego.BeeApp, beego.BConfig, beego.GlobalSessions = oldApp, oldConfig, oldSessions
		if old404 == nil {
			delete(beego.ErrorMaps, "404")
		} else {
			beego.ErrorMaps["404"] = old404
		}
		if err := webbase.Configure(oldURL); err != nil {
			t.Error(err)
		}
	})

	setPrefixTestConfig(t, "web_base_url", prefix)
	config := *oldConfig
	config.WebConfig.StaticDir = make(map[string]string)
	beego.BConfig = &config
	beego.BeeApp = beego.NewHttpSever()
	manager, err := session.NewManager("memory", &session.ManagerConfig{
		CookieName:      "management-session",
		EnableSetCookie: true,
		Gclifetime:      3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	beego.GlobalSessions = manager
	if err := Init(); err != nil {
		t.Fatal(err)
	}
	beego.SetStaticPath(webbase.Route+"/static", filepath.Join(common.GetRunPath(), "web", "static"))
	beego.BeeApp.Handlers.Init()
	return beego.BeeApp.Handlers
}

func setPrefixTestConfig(t *testing.T, key, value string) {
	t.Helper()
	old := beego.AppConfig.DefaultString(key, "")
	if err := beego.AppConfig.Set(key, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := beego.AppConfig.Set(key, old); err != nil {
			t.Error(err)
		}
	})
}
