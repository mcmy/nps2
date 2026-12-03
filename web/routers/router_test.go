package routers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/lib/webbase"
)

func TestManagementRouteStartsSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		base string
	}{
		{name: "root"},
		{name: "prefix", base: "/nps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previousApp, previousSession := beego.BeeApp, beego.GlobalSessions
			previousBase := beego.AppConfig.DefaultString("web_base_url", "")
			previousURL := webbase.URL
			previousOn, previous404 := beego.BConfig.WebConfig.Session.SessionOn, beego.ErrorMaps["404"]
			t.Cleanup(func() {
				beego.BeeApp, beego.GlobalSessions = previousApp, previousSession
				if err := beego.AppConfig.Set("web_base_url", previousBase); err != nil {
					t.Error(err)
				}
				if err := webbase.Configure(previousURL); err != nil {
					t.Error(err)
				}
				beego.BConfig.WebConfig.Session.SessionOn = previousOn
				if previous404 == nil {
					delete(beego.ErrorMaps, "404")
				} else {
					beego.ErrorMaps["404"] = previous404
				}
			})
			beego.BeeApp = beego.NewHttpSever()
			if err := beego.AppConfig.Set("web_base_url", tc.base); err != nil {
				t.Fatal(err)
			}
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
			if err := Init(); err != nil {
				t.Fatal(err)
			}
			beego.BeeApp.Handlers.Init()

			request := httptest.NewRequest(http.MethodGet, tc.base+"/management/meta", nil)
			response := httptest.NewRecorder()
			beego.BeeApp.Handlers.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d: %s", request.URL.Path, response.Code, response.Body)
			}
			var meta struct {
				LoginNonce string `json:"login_nonce"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &meta); err != nil {
				t.Fatal(err)
			}
			cookies := response.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != "management-session" {
				t.Fatalf("GET %s returned cookies %v", request.URL.Path, cookies)
			}
			store, err := manager.GetSessionStore(cookies[0].Value)
			if err != nil {
				t.Fatal(err)
			}
			if meta.LoginNonce == "" || store.Get(request.Context(), "login_nonce") != meta.LoginNonce {
				t.Fatal("management route did not save its login nonce in the session")
			}
		})
	}
}
