package controllers

import "github.com/mcmy/nps2/lib/file"

type GlobalController struct {
	BaseController
}

func (s *GlobalController) Index() {
	if !s.isAdmin {
		return
	}

	s.Data["menu"] = "global"
	s.SetInfo("global")
	s.display("global/index")

	global := file.GetDb().GetGlobal()
	if global == nil {
		return
	}
	s.Data["globalBlackIpList"] = global.BlackIpList.Text("\r\n")
}

func (s *GlobalController) Save() {
	if !s.isAdmin {
		return
	}

	if s.Ctx.Request.Method == "GET" {
		s.Data["menu"] = "global"
		s.SetInfo("save global")
		s.display()
		return
	}

	if err := file.GetDb().SaveGlobal(s.GetString("globalBlackIpList")); err != nil {
		s.AjaxErr(err.Error())
		return
	}
	s.AjaxOk("save success")
}

// BanList 封禁列表管理页面
func (s *GlobalController) BanList() {
	if !s.isAdmin {
		return
	}

	if s.Ctx.Request.Method == "GET" {
		s.Data["menu"] = "banlist"
		s.SetInfo("banlist")
		s.display("global/banlist")
		return
	}

	list := GetLoginBanList()
	s.Data["json"] = map[string]interface{}{
		"rows":  list,
		"total": len(list),
	}
	s.ServeJSON()
}

// Unban 解除指定key的封禁
func (s *GlobalController) Unban() {
	if !s.isAdmin {
		return
	}
	key := s.GetString("key")
	if key == "" {
		s.AjaxErr("key is required")
		return
	}
	if RemoveLoginBan(key) {
		s.AjaxOk("unban success")
	} else {
		s.AjaxErr("record not found")
	}
}

// UnbanAll 清除所有封禁记录
func (s *GlobalController) UnbanAll() {
	if !s.isAdmin {
		return
	}

	RemoveAllLoginBan()
	s.AjaxOk("all records cleared")
}

// BanClean 强制清理失效条目
func (s *GlobalController) BanClean() {
	if !s.isAdmin {
		return
	}

	CleanBanRecord(true)
	s.AjaxOk("operation success")
}
