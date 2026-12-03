package routers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/webbase"
)

type managementMeta struct {
	LoginNonce string            `json:"login_nonce"`
	PublicKey  string            `json:"public_key"`
	Routes     map[string]string `json:"routes"`
	Session    struct {
		Authenticated bool   `json:"authenticated"`
		IsAdmin       bool   `json:"is_admin"`
		Username      string `json:"username"`
	} `json:"session"`
	Captcha struct {
		URL string `json:"url"`
	} `json:"captcha"`
}

func setConfig(t *testing.T, key, value string) {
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

func managementRouter(t *testing.T, base, provider string) (http.Handler, *session.Manager) {
	t.Helper()
	previousApp, previousSession, previousCfg := beego.BeeApp, beego.GlobalSessions, beego.BConfig
	previousURL, previous404 := webbase.URL, beego.ErrorMaps["404"]
	t.Cleanup(func() {
		beego.BeeApp, beego.GlobalSessions, beego.BConfig = previousApp, previousSession, previousCfg
		if err := webbase.Configure(previousURL); err != nil {
			t.Error(err)
		}
		if previous404 == nil {
			delete(beego.ErrorMaps, "404")
		} else {
			beego.ErrorMaps["404"] = previous404
		}
	})
	setConfig(t, "web_base_url", base)
	config := *previousCfg
	config.WebConfig.Session.SessionOn = false
	config.WebConfig.StaticDir = make(map[string]string)
	beego.BConfig = &config
	beego.BeeApp = beego.NewHttpSever()

	managerConfig := &session.ManagerConfig{
		CookieName:      "management-session",
		EnableSetCookie: true,
		Gclifetime:      3600,
	}
	manager, err := session.NewManager(provider, managerConfig)
	if err != nil {
		t.Fatal(err)
	}
	beego.GlobalSessions = manager
	if err := Init(); err != nil {
		t.Fatal(err)
	}
	beego.SetStaticPath(webbase.Route+"/static", filepath.Join(common.GetRunPath(), "web", "static"))
	beego.BeeApp.Handlers.Init()
	var handler http.Handler = beego.BeeApp.Handlers
	return handler, manager
}

func managementRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func getMeta(t *testing.T, rec *httptest.ResponseRecorder) managementMeta {
	t.Helper()
	var meta managementMeta
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &meta) != nil || meta.LoginNonce == "" {
		t.Fatalf("management meta: status %d, %s", rec.Code, rec.Body)
	}
	return meta
}

func getSessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "management-session" {
			return cookie
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

func TestManagementRoutes(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	oldPath := common.ConfPath
	common.ConfPath = repo
	t.Cleanup(func() { common.ConfPath = oldPath })
	setConfig(t, "web_username", "admin")
	setConfig(t, "web_password", "password")
	setConfig(t, "open_captcha", "true")

	for _, base := range []string{"", "/nps", "/ops%20panel", "/ops/index.html"} {
		t.Run(base+"/", func(t *testing.T) {
			handler, manager := managementRouter(t, base, "memory")
			metaResponse := managementRequest(handler, http.MethodGet, base+"/management/meta", nil, nil)
			meta := getMeta(t, metaResponse)
			if got := meta.Routes["session"]; got != base+"/login/verify" {
				t.Errorf("login URL = %q", got)
			}
			cookie := getSessionCookie(t, metaResponse)
			store, err := manager.GetSessionStore(cookie.Value)
			if err != nil {
				t.Fatal(err)
			}
			if store.Get(t.Context(), "login_nonce") != meta.LoginNonce {
				t.Fatal("management route did not save its login nonce in the session")
			}

			home := managementRequest(handler, http.MethodGet, base+"/", nil, cookie)
			jsPath := base + "/static/app/assets/app.js"
			if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), `component-url="`+jsPath+`?v=`) ||
				!strings.Contains(home.Body.String(), `name="nps-base-url" content="`+base+`"`) {
				t.Errorf("homepage did not publish its configured URLs, status %d", home.Code)
			}
			js := managementRequest(handler, http.MethodGet, jsPath, nil, nil)
			if js.Code != http.StatusOK || !strings.Contains(js.Header().Get("Content-Type"), "javascript") {
				t.Errorf("static JavaScript returned %d, %q", js.Code, js.Header().Get("Content-Type"))
			}
			if !strings.HasPrefix(meta.Captcha.URL, base+"/captcha/") {
				t.Fatalf("captcha URL = %q", meta.Captcha.URL)
			}
			captcha := managementRequest(handler, http.MethodGet, meta.Captcha.URL, nil, nil)
			if captcha.Code != http.StatusOK || !bytes.HasPrefix(captcha.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
				t.Errorf("captcha returned %d, %q", captcha.Code, captcha.Header().Get("Content-Type"))
			}
			for _, path := range []string{"/login/index", "/client/list"} {
				redirect := managementRequest(handler, http.MethodGet, base+path, nil, cookie)
				if redirect.Code != http.StatusFound || redirect.Header().Get("Location") != base+"/" {
					t.Errorf("%s returned %d, %q", path, redirect.Code, redirect.Header().Get("Location"))
				}
			}
		})
	}
}

func TestImplicitManagementLogin(t *testing.T) {
	setConfig(t, "web_username", "")
	setConfig(t, "web_password", "")
	setConfig(t, "totp_secret", "")
	handler, _ := managementRouter(t, "/nps", "memory")
	legacy := managementRequest(handler, http.MethodGet, "/nps/login/index", nil, nil)
	if legacy.Code != http.StatusFound || legacy.Header().Get("Location") != "/nps/" {
		t.Errorf("legacy implicit login returned %d, %q", legacy.Code, legacy.Header().Get("Location"))
	}
	for _, cookie := range []*http.Cookie{nil, getSessionCookie(t, legacy)} {
		meta := getMeta(t, managementRequest(handler, http.MethodGet, "/nps/management/meta", nil, cookie))
		if !meta.Session.Authenticated || !meta.Session.IsAdmin {
			t.Error("configured implicit login did not establish an administrator session")
		}
	}
}
