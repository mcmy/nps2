package routers

import (
	"net/http"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/webbase"
	"github.com/mcmy/nps2/web/controllers"
)

func Init() error {
	if err := webbase.Configure(beego.AppConfig.DefaultString("web_base_url", "")); err != nil {
		return err
	}
	// Beego captures the session setting when it registers each route.
	beego.BConfig.WebConfig.Session.SessionOn = true
	// Handle 404
	beego.ErrorHandler("404", func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(http.StatusNotFound)
	})
	controllers.InitLogin()
	webBaseUrl := webbase.Route
	if len(webBaseUrl) > 0 {
		ns := beego.NewNamespace(webBaseUrl,
			beego.NSRouter("/security/keys", &controllers.PasskeyController{}, "post:Handle"),
			beego.NSRouter("/", &controllers.ManagementController{}, "get:Index"),
			beego.NSRouter("/management/meta", &controllers.ManagementController{}, "get:Meta"),
			beego.NSRouter("/management/global", &controllers.ManagementController{}, "*:Global"),
			beego.NSAutoRouter(&controllers.IndexController{}),
			beego.NSAutoRouter(&controllers.LoginController{}),
			beego.NSAutoRouter(&controllers.ClientController{}),
			beego.NSAutoRouter(&controllers.AuthController{}),
			beego.NSAutoRouter(&controllers.GlobalController{}),
		)
		beego.AddNamespace(ns)
	} else {
		beego.Router("/security/keys", &controllers.PasskeyController{}, "post:Handle")
		beego.Router("/", &controllers.ManagementController{}, "get:Index")
		beego.Router("/management/meta", &controllers.ManagementController{}, "get:Meta")
		beego.Router("/management/global", &controllers.ManagementController{}, "*:Global")
		beego.AutoRouter(&controllers.IndexController{})
		beego.AutoRouter(&controllers.LoginController{})
		beego.AutoRouter(&controllers.ClientController{})
		beego.AutoRouter(&controllers.AuthController{})
		beego.AutoRouter(&controllers.GlobalController{})
	}
	return nil
}
