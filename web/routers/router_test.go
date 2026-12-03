package routers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
)

func setConfig(t *testing.T, key, value string) {
	t.Helper()
	previous := beego.AppConfig.DefaultString(key, "")
	if err := beego.AppConfig.Set(key, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := beego.AppConfig.Set(key, previous); err != nil {
			t.Error(err)
		}
	})
}

func managementRouter(t *testing.T, base string) (http.Handler, *session.Manager) {
	t.Helper()
	previousApp, previousSession := beego.BeeApp, beego.GlobalSessions
	previousOn, previous404 := beego.BConfig.WebConfig.Session.SessionOn, beego.ErrorMaps["404"]
	t.Cleanup(func() {
		beego.BeeApp, beego.GlobalSessions = previousApp, previousSession
		beego.BConfig.WebConfig.Session.SessionOn = previousOn
		if previous404 == nil {
			delete(beego.ErrorMaps, "404")
		} else {
			beego.ErrorMaps["404"] = previous404
		}
	})
	setConfig(t, "web_base_url", base)
	beego.BeeApp = beego.NewHttpSever()
	beego.BConfig.WebConfig.Session.SessionOn = false
	manager, err := session.NewManager("memory", &session.ManagerConfig{
		CookieName:      "management-session",
		EnableSetCookie: true,
		Gclifetime:      3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	beego.GlobalSessions = manager
	Init()
	beego.BeeApp.Handlers.Init()
	return beego.BeeApp.Handlers, manager
}

type managementMeta struct {
	LoginNonce string `json:"login_nonce"`
	Session    struct {
		Authenticated bool `json:"authenticated"`
		IsAdmin       bool `json:"is_admin"`
	} `json:"session"`
}

func getManagementMeta(t *testing.T, response *httptest.ResponseRecorder) managementMeta {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("management meta returned %d: %s", response.Code, response.Body)
	}
	var meta managementMeta
	if err := json.Unmarshal(response.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

func getManagementSession(t *testing.T, response *httptest.ResponseRecorder, manager *session.Manager) session.Store {
	t.Helper()
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "management-session" {
		t.Fatalf("expected a management session cookie, got %v", cookies)
	}
	store, err := manager.GetSessionStore(cookies[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestManagementRouteStartsSession(t *testing.T) {
	setConfig(t, "web_username", "admin")
	setConfig(t, "web_password", "password")
	for _, tc := range []struct {
		name string
		base string
	}{
		{name: "root"},
		{name: "prefix", base: "/nps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, manager := managementRouter(t, tc.base)
			request := httptest.NewRequest(http.MethodGet, tc.base+"/management/meta", nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			meta := getManagementMeta(t, response)
			store := getManagementSession(t, response, manager)
			if meta.LoginNonce == "" || store.Get(request.Context(), "login_nonce") != meta.LoginNonce {
				t.Fatal("management route did not save its login nonce in the session")
			}
			if meta.Session.Authenticated || meta.Session.IsAdmin {
				t.Fatal("fresh session should be anonymous when login requires credentials")
			}

			for _, path := range []string{"/login/index", "/client/list"} {
				redirect := httptest.NewRecorder()
				handler.ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, tc.base+path, nil))
				if redirect.Code != http.StatusFound || redirect.Header().Get("Location") != tc.base+"/" {
					t.Errorf("GET %s returned %d, %q", path, redirect.Code, redirect.Header().Get("Location"))
				}
			}
		})
	}
}

func TestImplicitManagementLogin(t *testing.T) {
	setConfig(t, "web_username", "")
	setConfig(t, "web_password", "")
	setConfig(t, "totp_secret", "")
	const base = "/nps"
	handler, manager := managementRouter(t, base)

	for _, path := range []string{"/login/index", "/management/meta"} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, base+path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if path == "/login/index" {
				if response.Code != http.StatusFound || response.Header().Get("Location") != base+"/" {
					t.Fatalf("legacy login returned %d, %q", response.Code, response.Header().Get("Location"))
				}
			} else {
				meta := getManagementMeta(t, response)
				if !meta.Session.Authenticated || !meta.Session.IsAdmin {
					t.Error("management meta did not report an authenticated administrator")
				}
			}
			store := getManagementSession(t, response, manager)
			if store.Get(request.Context(), "auth") != true || store.Get(request.Context(), "isAdmin") != true {
				t.Error("credential-free login did not save the administrator session")
			}
		})
	}
}
