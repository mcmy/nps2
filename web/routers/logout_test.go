package routers

import (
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
	"sync"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/websession"
	"github.com/mcmy/nps2/server"
)

type logoutMeta struct {
	LoginNonce string            `json:"login_nonce"`
	PublicKey  string            `json:"public_key"`
	Routes     map[string]string `json:"routes"`
	Actions    []struct {
		Resource string `json:"resource"`
	} `json:"actions"`
	Session struct {
		Authenticated bool   `json:"authenticated"`
		IsAdmin       bool   `json:"is_admin"`
		Username      string `json:"username"`
	} `json:"session"`
}

func setLogoutConfig(t *testing.T, key, value string) {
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

func logoutRouter(t *testing.T, base, provider string) (http.Handler, *session.Manager) {
	t.Helper()
	previousApp, previousSession, previousCfg := beego.BeeApp, beego.GlobalSessions, beego.BConfig
	previous404 := beego.ErrorMaps["404"]
	t.Cleanup(func() {
		beego.BeeApp, beego.GlobalSessions, beego.BConfig = previousApp, previousSession, previousCfg
		if previous404 == nil {
			delete(beego.ErrorMaps, "404")
		} else {
			beego.ErrorMaps["404"] = previous404
		}
	})
	setLogoutConfig(t, "web_base_url", base)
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
		managerConfig.EnableSidInURLQuery = true
	}
	manager, err := session.NewManager(name, managerConfig)
	if err != nil {
		t.Fatal(err)
	}
	beego.GlobalSessions = manager
	Init()
	beego.BeeApp.Handlers.Init()
	var handler http.Handler = beego.BeeApp.Handlers
	if provider == "file" {
		handler = websession.ProtectFileRequests(handler, managerConfig)
	}
	return handler, manager
}

func logoutRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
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

func getLogoutMeta(t *testing.T, rec *httptest.ResponseRecorder) logoutMeta {
	t.Helper()
	var meta logoutMeta
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &meta) != nil || meta.LoginNonce == "" {
		t.Fatalf("management meta: status %d, %s", rec.Code, rec.Body)
	}
	return meta
}

func getLogoutCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "management-session" {
			return cookie
		}
	}
	t.Fatal("missing session cookie")
	return nil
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

	oldBridge := server.Bridge
	server.Bridge = &bridge.Bridge{Register: new(sync.Map)}
	t.Cleanup(func() { server.Bridge = oldBridge })

	crypt.InitTls(tls.Certificate{})
	setLogoutConfig(t, "web_username", "admin")
	setLogoutConfig(t, "web_password", "password")
	setLogoutConfig(t, "allow_user_login", "true")
	setLogoutConfig(t, "open_captcha", "false")
	setLogoutConfig(t, "secure_mode", "false")
	setLogoutConfig(t, "auth_key", "api-key")
	for _, provider := range []string{"memory", "file"} {
		t.Run(provider, func(t *testing.T) {
			const base = "/nps"
			handler, manager := logoutRouter(t, base, provider)
			metaResponse := logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, nil)
			meta, cookie := getLogoutMeta(t, metaResponse), getLogoutCookie(t, metaResponse)
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatal("fresh session should be anonymous")
			}

			global := base + "/management/global"
			form := url.Values{"entry_acl_rules": {"192.0.2.1"}}
			// Previous versions could leave an administrator flag on a logged-out SID.
			store, err := manager.GetSessionStore(cookie.Value)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Set(t.Context(), "isAdmin", true); err != nil {
				t.Fatal(err)
			}
			store.SessionRelease(t.Context(), httptest.NewRecorder())
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				if rec := logoutRequest(handler, method, global, form, cookie); rec.Code != http.StatusForbidden {
					t.Errorf("stale administrator session %s returned %d", method, rec.Code)
				}
			}
			meta = getLogoutMeta(t, logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie))
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatalf("stale administrator flag exposed in metadata: %+v", meta.Session)
			}
			for _, action := range meta.Actions {
				if action.Resource == "settings_global" || action.Resource == "security_bans" {
					t.Errorf("stale administrator flag exposed %s actions", action.Resource)
				}
			}

			loginForLogout(t, handler, meta, cookie, "admin", "password")
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec := logoutRequest(handler, method, global, form, cookie)
				if rec.Code != http.StatusOK {
					t.Fatalf("authenticated %s returned %d: %s", method, rec.Code, rec.Body)
				}
			}

			out := logoutRequest(handler, http.MethodGet, meta.Routes["logout"], nil, cookie)
			if out.Code != http.StatusFound || out.Header().Get("Location") != base+"/" || getLogoutCookie(t, out).MaxAge >= 0 {
				t.Fatalf("logout returned %d, %v", out.Code, out.Header())
			}
			exists, err := manager.GetProvider().SessionExist(t.Context(), cookie.Value)
			if err != nil || exists {
				t.Fatalf("old session still exists: %t, %v", exists, err)
			}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec := logoutRequest(handler, method, global, form, cookie)
				if rec.Code != http.StatusForbidden {
					t.Errorf("logged-out %s returned %d: %s", method, rec.Code, rec.Body)
				}
			}
			metaResponse = logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie)
			oldSID := cookie.Value
			meta, cookie = getLogoutMeta(t, metaResponse), getLogoutCookie(t, metaResponse)
			if meta.Session.Authenticated || meta.Session.IsAdmin || cookie.Value == oldSID {
				t.Fatal("old SID did not get a new anonymous session")
			}

			timestamp := strconv.FormatInt(common.TimeNow().Unix(), 10)
			apiForm := url.Values{"timestamp": {timestamp}, "auth_key": {crypt.Md5("api-key" + timestamp)}}
			checkAPI := func() {
				api := logoutRequest(handler, http.MethodPost, base+"/global/banlist", apiForm, cookie)
				if api.Code != http.StatusOK || !strings.Contains(api.Body.String(), `"rows"`) {
					t.Fatalf("API credential rejected: %d, %s", api.Code, api.Body)
				}
				if rec := logoutRequest(handler, http.MethodPost, global, form, cookie); rec.Code != http.StatusForbidden {
					t.Errorf("session retained permission after API request: %d", rec.Code)
				}
			}
			checkAPI()
			meta = getLogoutMeta(t, logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie))
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatalf("anonymous session gained an API administrator role: %+v", meta.Session)
			}

			loginForLogout(t, handler, meta, cookie, "tenant", "tenant-password")
			checkAPI()
			tenant := getLogoutMeta(t, logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, cookie))
			if !tenant.Session.Authenticated || tenant.Session.IsAdmin || tenant.Session.Username != "tenant" {
				t.Fatalf("ordinary session gained an API administrator role: %+v", tenant.Session)
			}
			if provider == "file" {
				testConcurrentFileLogout(t, handler, manager, base, meta.Routes["logout"], cookie)
				for _, transport := range []string{"header", "query"} {
					metaResponse := logoutRequest(handler, http.MethodGet, base+"/management/meta", nil, nil)
					meta, cookie := getLogoutMeta(t, metaResponse), getLogoutCookie(t, metaResponse)
					loginForLogout(t, handler, meta, cookie, "admin", "password")
					req := httptest.NewRequest(http.MethodGet, meta.Routes["logout"], nil)
					if transport == "header" {
						req.Header.Set("Management-Session", cookie.Value)
					} else {
						req.URL.RawQuery = url.Values{cookie.Name: {cookie.Value}}.Encode()
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					exists, err := manager.GetProvider().SessionExist(t.Context(), cookie.Value)
					if rec.Code != http.StatusFound || err != nil || exists {
						t.Errorf("%s session logout status=%d, session existence=%t, err=%v", transport, rec.Code, exists, err)
					}
				}
			}
		})
	}
}

type pendingSessionResponse struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (r *pendingSessionResponse) Write(body []byte) (int, error) {
	close(r.writing)
	<-r.release
	return r.ResponseRecorder.Write(body)
}

func testConcurrentFileLogout(t *testing.T, handler http.Handler, manager *session.Manager, base, logout string, cookie *http.Cookie) {
	t.Helper()
	response := &pendingSessionResponse{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	request := httptest.NewRequest(http.MethodGet, base+"/management/meta", nil)
	request.AddCookie(cookie)
	metaDone := make(chan struct{})
	go func() {
		defer close(metaDone)
		handler.ServeHTTP(response, request)
	}()
	select {
	case <-response.writing:
	case <-metaDone:
		t.Fatal("concurrent metadata request did not write a response")
	}

	logoutStarted := make(chan struct{})
	logoutDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		close(logoutStarted)
		logoutDone <- logoutRequest(handler, http.MethodGet, logout, nil, cookie)
	}()
	<-logoutStarted
	var out *httptest.ResponseRecorder
	select {
	case out = <-logoutDone:
		t.Error("logout finished while a request still held the same file session")
	case <-time.After(20 * time.Millisecond):
	}
	close(response.release)
	<-metaDone
	if out == nil {
		out = <-logoutDone
	}
	exists, err := manager.GetProvider().SessionExist(t.Context(), cookie.Value)
	if out.Code != http.StatusFound || err != nil || exists {
		t.Errorf("concurrent logout status=%d, session existence=%t, err=%v", out.Code, exists, err)
	}
}

func loginForLogout(t *testing.T, handler http.Handler, meta logoutMeta, cookie *http.Cookie, username, password string) {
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
	rec := logoutRequest(handler, http.MethodPost, meta.Routes["session"], form, cookie)
	var result struct{ Status int }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Status != 1 {
		t.Fatalf("%s login failed: %d, %s", username, rec.Code, rec.Body)
	}
}
