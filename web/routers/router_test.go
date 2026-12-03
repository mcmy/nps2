package routers

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/webbase"
	"github.com/mcmy/nps2/lib/websession"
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
	name := provider
	if provider == "file" {
		var err error
		name, err = websession.FileProviderName()
		if err != nil {
			t.Fatal(err)
		}
		managerConfig.ProviderConfig = t.TempDir()
		managerConfig.EnableSidInHTTPHeader = true
		managerConfig.SessionNameInHTTPHeader = "Management-Session"
	}
	manager, err := session.NewManager(name, managerConfig)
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
	if provider == "file" {
		handler = websession.ProtectFileRequests(handler, managerConfig)
	}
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

func TestManagementGlobalMethods(t *testing.T) {
	for _, base := range []string{"", "/ops%20panel"} {
		t.Run(base+"/", func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "conf"), 0700); err != nil {
				t.Fatal(err)
			}
			db := file.GetDb()
			oldDB := db.JsonDb
			db.JsonDb = file.NewJsonDb(root)
			t.Cleanup(func() { db.JsonDb = oldDB })

			handler, manager := managementRouter(t, base, "memory")
			path := base + "/management/global"
			sessionResponse := httptest.NewRecorder()
			store, err := manager.SessionStart(sessionResponse, httptest.NewRequest(http.MethodGet, path, nil))
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"auth", "isAdmin"} {
				if err := store.Set(t.Context(), key, true); err != nil {
					t.Fatal(err)
				}
			}
			store.SessionRelease(t.Context(), sessionResponse)
			cookie := getSessionCookie(t, sessionResponse)

			checkRead := func(wantRules string) {
				t.Helper()
				rec := managementRequest(handler, http.MethodGet, path, nil, cookie)
				var result struct {
					Item *struct {
						Rules string `json:"entry_acl_rules"`
					} `json:"item"`
				}
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Item == nil || result.Item.Rules != wantRules {
					t.Fatalf("GET returned %d, %s, want rules %q", rec.Code, rec.Body, wantRules)
				}
			}
			checkRead("")
			const rules = "192.0.2.1"
			post := managementRequest(handler, http.MethodPost, path, url.Values{"entry_acl_rules": {rules}}, cookie)
			var saved struct{ Status int }
			if post.Code != http.StatusOK || json.Unmarshal(post.Body.Bytes(), &saved) != nil || saved.Status != 1 {
				t.Fatalf("POST returned %d, %s", post.Code, post.Body)
			}
			checkRead(rules)

			for _, method := range []string{http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, http.MethodTrace, http.MethodConnect, "CUSTOM"} {
				for _, sessionCookie := range []*http.Cookie{nil, cookie} {
					rec := managementRequest(handler, method, path, nil, sessionCookie)
					if allow := rec.Header().Get("Allow"); rec.Code != http.StatusMethodNotAllowed || allow != "GET, POST" {
						t.Errorf("%s (authenticated=%t) returned %d, Allow=%q", method, sessionCookie != nil, rec.Code, allow)
					}
				}
			}
			checkRead(rules)
		})
	}
}

func TestManagementLogout(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "conf"), 0700); err != nil {
		t.Fatal(err)
	}
	oldPath := common.ConfPath
	common.ConfPath = root
	t.Cleanup(func() { common.ConfPath = oldPath })
	db := file.GetDb()
	oldDB := db.JsonDb
	db.JsonDb = file.NewJsonDb(root)
	t.Cleanup(func() { db.JsonDb = oldDB })
	client := file.NewClient("test-key", true, false)
	client.Id, client.WebUserName, client.WebPassword = 1, "tenant", "tenant-password"
	db.JsonDb.Clients.Store(client.Id, client)

	crypt.InitTls(tls.Certificate{})
	setConfig(t, "web_username", "admin")
	setConfig(t, "web_password", "password")
	setConfig(t, "allow_user_login", "true")
	setConfig(t, "open_captcha", "false")
	setConfig(t, "secure_mode", "false")
	setConfig(t, "auth_key", "api-key")
	for _, provider := range []string{"memory", "file"} {
		t.Run(provider, func(t *testing.T) {
			const base = "/ops%20panel"
			handler, manager := managementRouter(t, base, provider)
			metaResponse := managementRequest(handler, http.MethodGet, base+"/management/meta", nil, nil)
			meta, cookie := getMeta(t, metaResponse), getSessionCookie(t, metaResponse)
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatal("fresh session should be anonymous")
			}

			login(t, handler, meta, cookie, "admin", "password")
			global := base + "/management/global"
			form := url.Values{"entry_acl_rules": {"192.0.2.1"}}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec := managementRequest(handler, method, global, form, cookie)
				if rec.Code != http.StatusOK {
					t.Fatalf("authenticated %s returned %d: %s", method, rec.Code, rec.Body)
				}
			}

			out := managementRequest(handler, http.MethodGet, meta.Routes["logout"], nil, cookie)
			if out.Code != http.StatusFound || out.Header().Get("Location") != base+"/" || getSessionCookie(t, out).MaxAge >= 0 {
				t.Fatalf("logout returned %d, %v", out.Code, out.Header())
			}
			exists, err := manager.GetProvider().SessionExist(t.Context(), cookie.Value)
			if err != nil || exists {
				t.Fatalf("old session still exists: %t, %v", exists, err)
			}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec := managementRequest(handler, method, global, form, cookie)
				if rec.Code != http.StatusForbidden {
					t.Errorf("logged-out %s returned %d: %s", method, rec.Code, rec.Body)
				}
			}
			metaResponse = managementRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie)
			meta, cookie = getMeta(t, metaResponse), getSessionCookie(t, metaResponse)
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatal("logged-out session metadata contains a role")
			}

			login(t, handler, meta, cookie, "tenant", "tenant-password")
			timestamp := strconv.FormatInt(common.TimeNow().Unix(), 10)
			apiForm := url.Values{"timestamp": {timestamp}, "auth_key": {crypt.Md5("api-key" + timestamp)}}
			api := managementRequest(handler, http.MethodPost, base+"/global/banlist", apiForm, cookie)
			if api.Code != http.StatusOK || !strings.Contains(api.Body.String(), `"rows"`) {
				t.Fatalf("API credential rejected: %d, %s", api.Code, api.Body)
			}
			tenant := getMeta(t, managementRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie))
			if !tenant.Session.Authenticated || tenant.Session.IsAdmin || tenant.Session.Username != "tenant" {
				t.Fatalf("ordinary session gained an API administrator role: %+v", tenant.Session)
			}
			if rec := managementRequest(handler, http.MethodPost, global, form, cookie); rec.Code != http.StatusForbidden {
				t.Errorf("ordinary user write returned %d", rec.Code)
			}
			if provider == "file" {
				req := httptest.NewRequest(http.MethodGet, meta.Routes["logout"], nil)
				req.Header.Set("Management-Session", cookie.Value)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				exists, err := manager.GetProvider().SessionExist(t.Context(), cookie.Value)
				if rec.Code != http.StatusFound || err != nil || exists {
					t.Errorf("header session logout status=%d, session existence=%t, err=%v", rec.Code, exists, err)
				}
			}
		})
	}
}

func login(t *testing.T, handler http.Handler, meta managementMeta, cookie *http.Cookie, username, password string) {
	t.Helper()
	block, _ := pem.Decode([]byte(meta.PublicKey))
	if block == nil {
		t.Fatal("management meta did not return an RSA public key")
	}
	public, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(crypt.LoginPayload{Nonce: meta.LoginNonce, Password: password, Timestamp: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := rsa.EncryptPKCS1v15(rand.Reader, public.(*rsa.PublicKey), payload)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"username": {username}, "password": {base64.StdEncoding.EncodeToString(ciphertext)}}
	rec := managementRequest(handler, http.MethodPost, meta.Routes["session"], form, cookie)
	var result struct{ Status int }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Status != 1 {
		t.Fatalf("%s login failed: %d, %s", username, rec.Code, rec.Body)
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
