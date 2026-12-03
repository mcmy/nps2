package file

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/rate"
)

// ACLMode: 0=off, 1=whitelist(deny-by-default), 2=blacklist(allow-by-default)
const (
	AclOff       = 0
	AclWhitelist = 1
	AclBlacklist = 2
)

type Flow struct {
	ExportFlow int64     // outbound traffic
	InletFlow  int64     // inbound traffic
	FlowLimit  int64     // traffic limit
	TimeLimit  time.Time // expire time
	sync.RWMutex
}

func (s *Flow) Add(in, out int64) {
	s.Lock()
	s.InletFlow += in
	s.ExportFlow += out
	s.Unlock()
}

func (s *Flow) Sub(in, out int64) {
	s.Lock()
	s.InletFlow -= in
	s.ExportFlow -= out
	if s.InletFlow < 0 {
		s.InletFlow = 0
	}
	if s.ExportFlow < 0 {
		s.ExportFlow = 0
	}
	s.Unlock()
}

type Config struct {
	U        string // username
	P        string // password
	Compress bool
	Crypt    bool
}

type Client struct {
	ingress         *rate.LiveBudget
	Cnf             *Config
	Id              int        // id
	VerifyKey       string     // verify key
	Mode            string     // bridge mode
	Addr            string     // client ip
	LocalAddr       string     // client local ip
	Remark          string     // remark
	Status          bool       // allowed to connect
	IsConnect       bool       // connected now
	RateLimit       int        // rate limit (KB/s)
	Flow            *Flow      // flow
	ExportFlow      int64      // outbound flow
	InletFlow       int64      // inbound flow
	Rate            *rate.Rate // rate limiter
	NoStore         bool       // do not store to file
	NoDisplay       bool       // do not display on web
	MaxConn         int        // max concurrent connections
	NowConn         int32      // current connections
	WebUserName     string     // web username
	WebPassword     string     // web password
	WebTotpSecret   string     // web totp secret
	ConfigConnAllow bool       // allowed by config file
	MaxTunnelNum    int
	Version         string
	BlackIpList     IPBlacklist
	CreateTime      string
	LastOnlineTime  string
	sync.RWMutex
}

func NewClient(vKey string, noStore bool, noDisplay bool) *Client {
	return &Client{
		Cnf:       new(Config),
		Id:        0,
		VerifyKey: vKey,
		Addr:      "",
		Remark:    "",
		Status:    true,
		IsConnect: false,
		RateLimit: 0,
		Flow:      new(Flow),
		Rate:      nil,
		NoStore:   noStore,
		RWMutex:   sync.RWMutex{},
		NoDisplay: noDisplay,
	}
}

func (s *Client) AddConn() {
	atomic.AddInt32(&s.NowConn, 1)
}

func (s *Client) CutConn() {
	atomic.AddInt32(&s.NowConn, -1)
}

func (s *Client) GetConn() bool {
	for {
		current := atomic.LoadInt32(&s.NowConn)
		valid := max(current, 0)
		if valid == 1<<31-1 || (s.MaxConn != 0 && int(valid) >= s.MaxConn) {
			return false
		}
		if atomic.CompareAndSwapInt32(&s.NowConn, current, valid+1) {
			return true
		}
	}
}

func (s *Client) HasTunnel(t *Tunnel) (tt *Tunnel, exist bool) {
	GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		v := value.(*Tunnel)
		if v.Mode != ModeClientLink && v.Client.Id == s.Id && ((v.Port == t.Port && t.Port != 0) || (v.Password == t.Password && t.Password != "")) {
			exist = true
			tt = v
			return false
		}
		return true
	})
	return
}

func (s *Client) GetTunnelNum() (num int) {
	GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		v := value.(*Tunnel)
		if v.Client.Id == s.Id {
			num++
		}
		return true
	})

	GetDb().JsonDb.Hosts.Range(func(key, value interface{}) bool {
		v := value.(*Host)
		if v.Client.Id == s.Id {
			num++
		}
		return true
	})
	return
}

func (s *Client) HasHost(h *Host) (hh *Host, exist bool) {
	GetDb().JsonDb.Hosts.Range(func(key, value interface{}) bool {
		v := value.(*Host)
		if v.Client.Id == s.Id && v.Host == h.Host && h.Location == v.Location {
			exist = true
			hh = v
			return false
		}
		return true
	})
	return
}

func (s *Client) EnsureWebPassword() {
	if s.WebTotpSecret != "" {
		if !crypt.IsValidTOTPSecret(s.WebTotpSecret) {
			s.WebTotpSecret, _ = crypt.GenerateTOTPSecret()
		}
	}
	if idx := strings.LastIndex(s.WebPassword, common.TOTP_SEQ); idx != -1 {
		secret := s.WebPassword[idx+len(common.TOTP_SEQ):]
		s.WebPassword = s.WebPassword[:idx]
		if !crypt.IsValidTOTPSecret(secret) {
			secret, _ = crypt.GenerateTOTPSecret()
		}
		s.WebTotpSecret = secret
	}
}

type Tunnel struct {
	ingressHost    *Host
	TargetClientId int    `json:",omitempty"`
	TargetPort     int    `json:",omitempty"`
	LinkProtocol   string `json:",omitempty"`
	LinkCrypt      bool   `json:",omitempty"`
	LinkRateLimit  int    `json:",omitempty"` // shared by all streams and both directions, KiB/s
	Id             int
	Port           int
	ServerIp       string
	Mode           string
	Status         bool
	LinkRouteCycle bool `json:",omitempty"`
	RunStatus      bool
	Client         *Client
	Ports          string
	Flow           *Flow
	RateLimit      int        // per-direction rate limit (KB/s), 0 means unlimited
	RateIn         *rate.Rate `json:"-"`
	RateOut        *rate.Rate `json:"-"`
	NowConn        int32
	Password       string
	Remark         string
	TargetAddr     string
	TargetType     string
	DestAclMode    int              // 0=off, 1=whitelist, 2=blacklist
	DestAclRules   string           // raw rules text
	DestAclSet     *common.ProxyACL `json:"-"`
	NoStore        bool
	IsHttp         bool
	HttpProxy      bool
	Socks5Proxy    bool
	LocalPath      string
	StripPre       string
	ReadOnly       bool
	Target         *Target
	RangeParent    *Tunnel `json:"-"`
	UserAuth       *MultiAccount
	MultiAccount   *MultiAccount
	Health
	sync.RWMutex
}

// Clone returns an independently editable tunnel value while retaining shared
// runtime dependencies such as the client and rate limiters. Mutable persisted
// values are copied so a failed edit can restore the original task safely.
func (s *Tunnel) Clone() *Tunnel {
	if s == nil {
		return nil
	}
	s.RLock()
	clone := &Tunnel{
		TargetClientId: s.TargetClientId,
		TargetPort:     s.TargetPort,
		LinkProtocol:   s.LinkProtocol,
		LinkCrypt:      s.LinkCrypt,
		LinkRateLimit:  s.LinkRateLimit,

		Id:           s.Id,
		Port:         s.Port,
		ServerIp:     s.ServerIp,
		Mode:         s.Mode,
		Status:       s.Status,
		RunStatus:    s.RunStatus,
		Client:       s.Client,
		Ports:        s.Ports,
		RateLimit:    s.RateLimit,
		RateIn:       s.RateIn,
		RateOut:      s.RateOut,
		NowConn:      atomic.LoadInt32(&s.NowConn),
		Password:     s.Password,
		Remark:       s.Remark,
		TargetAddr:   s.TargetAddr,
		TargetType:   s.TargetType,
		DestAclMode:  s.DestAclMode,
		DestAclRules: s.DestAclRules,
		DestAclSet:   s.DestAclSet,
		NoStore:      s.NoStore,
		IsHttp:       s.IsHttp,
		HttpProxy:    s.HttpProxy,
		Socks5Proxy:  s.Socks5Proxy,
		LocalPath:    s.LocalPath,
		StripPre:     s.StripPre,
		ReadOnly:     s.ReadOnly,
		RangeParent:  s.RangeParent,
	}
	flow := s.Flow
	target := s.Target
	userAuth := s.UserAuth
	multiAccount := s.MultiAccount
	s.RUnlock()

	if flow != nil {
		flow.RLock()
		clone.Flow = &Flow{ExportFlow: flow.ExportFlow, InletFlow: flow.InletFlow, FlowLimit: flow.FlowLimit, TimeLimit: flow.TimeLimit}
		flow.RUnlock()
	}
	clone.Target = cloneTarget(target)
	clone.UserAuth = cloneMultiAccount(userAuth)
	clone.MultiAccount = cloneMultiAccount(multiAccount)

	s.Health.RLock()
	clone.Health = Health{
		HealthCheckTimeout:  s.HealthCheckTimeout,
		HealthMaxFail:       s.HealthMaxFail,
		HealthCheckInterval: s.HealthCheckInterval,
		HealthNextTime:      s.HealthNextTime,
		HealthMap:           cloneStringIntMap(s.HealthMap),
		HttpHealthUrl:       s.HttpHealthUrl,
		HealthRemoveArr:     append([]string(nil), s.HealthRemoveArr...),
		HealthCheckType:     s.HealthCheckType,
		HealthCheckTarget:   s.HealthCheckTarget,
	}
	s.Health.RUnlock()
	return clone
}

func cloneTarget(target *Target) *Target {
	if target == nil {
		return nil
	}
	target.RLock()
	defer target.RUnlock()
	return &Target{
		nowIndex:      target.nowIndex,
		TargetStr:     target.TargetStr,
		TargetArr:     append([]string(nil), target.TargetArr...),
		LocalProxy:    target.LocalProxy,
		ProxyProtocol: target.ProxyProtocol,
	}
}

func cloneMultiAccount(account *MultiAccount) *MultiAccount {
	if account == nil {
		return nil
	}
	clone := &MultiAccount{Content: account.Content}
	if account.AccountMap != nil {
		clone.AccountMap = make(map[string]string, len(account.AccountMap))
		for key, value := range account.AccountMap {
			clone.AccountMap[key] = value
		}
	}
	return clone
}

func cloneStringIntMap(source map[string]int) map[string]int {
	if source == nil {
		return nil
	}
	clone := make(map[string]int, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

func (t *Tunnel) SetRateLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	t.RateLimit = limit
	if t.RateIn == nil {
		t.RateIn = rate.NewRate(int64(limit) * 1024)
	} else {
		t.RateIn.ResetLimit(int64(limit) * 1024)
	}
	if t.RateOut == nil {
		t.RateOut = rate.NewRate(int64(limit) * 1024)
	} else {
		t.RateOut.ResetLimit(int64(limit) * 1024)
	}
	t.RateIn.Start()
	t.RateOut.Start()
}

func (t *Tunnel) CompileDestACL() {
	if t == nil {
		return
	}

	t.Lock()
	defer t.Unlock()

	// Invalid mode => off
	if t.DestAclMode != AclOff && t.DestAclMode != AclWhitelist && t.DestAclMode != AclBlacklist {
		t.DestAclMode = AclOff
	}

	// Normalize rules (store normalized form)
	t.DestAclRules = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(t.DestAclRules, "\r\n", "\n")))

	if t.DestAclMode == AclOff {
		t.DestAclSet = nil
		return
	}

	// Semantics:
	// - whitelist + empty rules => deny all
	// - blacklist + empty rules => allow all
	if t.DestAclRules == "" {
		if t.DestAclMode == AclWhitelist {
			t.DestAclSet = &common.ProxyACL{} // empty => never match => deny all
		} else {
			t.DestAclSet = nil // allow all
		}
		return
	}

	t.DestAclSet = common.ParseProxyACL(t.DestAclRules)
}

func (t *Tunnel) AllowsDestination(addr string) bool {
	if t == nil {
		return true
	}

	t.RLock()
	mode := t.DestAclMode
	rules := t.DestAclRules
	set := t.DestAclSet
	t.RUnlock()

	if mode != AclOff && mode != AclWhitelist && mode != AclBlacklist {
		mode = AclOff
	}

	if mode == AclOff {
		return true
	}

	// If not compiled (should be compiled at load/new/update), fall back safely.
	if set == nil {
		if rules == "" {
			return mode == AclBlacklist
		}
		// Compile once on-demand (rare path)
		t.CompileDestACL()
		t.RLock()
		mode = t.DestAclMode
		//rules = t.DestAclRules
		set = t.DestAclSet
		t.RUnlock()

		if mode == AclOff {
			return true
		}

		// if still nil:
		// - whitelist => deny all
		// - blacklist => allow all
		if set == nil {
			return mode == AclBlacklist
		}
	}

	matched := set.Allows(addr)
	if mode == AclWhitelist {
		return matched
	}
	// blacklist
	return !matched
}

func NewTunnelByHost(host *Host, port int) *Tunnel {
	t := &Tunnel{
		ingressHost:  host,
		ServerIp:     "0.0.0.0",
		Port:         port,
		Mode:         "tcp",
		Status:       !host.IsClose,
		RunStatus:    !host.IsClose,
		Client:       host.Client,
		Flow:         host.Flow,
		RateLimit:    host.RateLimit,
		NoStore:      true,
		Target:       host.Target,
		UserAuth:     host.UserAuth,
		MultiAccount: host.MultiAccount,
	}
	t.SetRateLimit(t.RateLimit)
	return t
}

func (s *Tunnel) Update(t *Tunnel) {
	s.TargetClientId = t.TargetClientId
	s.TargetPort = t.TargetPort
	s.LinkProtocol = t.LinkProtocol
	s.LinkCrypt = t.LinkCrypt
	s.LinkRateLimit = t.LinkRateLimit

	s.ServerIp = t.ServerIp
	s.Port = t.Port
	s.Ports = t.Ports
	s.Mode = t.Mode
	s.Password = t.Password
	s.Remark = t.Remark
	s.TargetType = t.TargetType
	s.HttpProxy = t.HttpProxy
	s.Socks5Proxy = t.Socks5Proxy
	s.DestAclMode = t.DestAclMode
	s.DestAclRules = t.DestAclRules
	s.DestAclSet = t.DestAclSet
	s.LocalPath = t.LocalPath
	s.StripPre = t.StripPre
	s.ReadOnly = t.ReadOnly
	s.Target = t.Target
	s.MultiAccount = t.MultiAccount
	s.RateLimit = t.RateLimit
	if t.RateIn != nil {
		s.RateIn = t.RateIn
	}
	if t.RateOut != nil {
		s.RateOut = t.RateOut
	}
}

func (s *Tunnel) AddConn() {
	if s.RangeParent != nil {
		s.RangeParent.AddConn()
		return
	}
	atomic.AddInt32(&s.NowConn, 1)
}

func (s *Tunnel) CutConn() {
	if s.RangeParent != nil {
		s.RangeParent.CutConn()
		return
	}
	atomic.AddInt32(&s.NowConn, -1)
}

type Health struct {
	HealthCheckTimeout  int
	HealthMaxFail       int
	HealthCheckInterval int
	HealthNextTime      time.Time
	HealthMap           map[string]int
	HttpHealthUrl       string
	HealthRemoveArr     []string
	HealthCheckType     string
	HealthCheckTarget   string
	sync.RWMutex
}

type Host struct {
	Id               int
	Host             string // host
	HeaderChange     string // request header change
	RespHeaderChange string // response header change
	HostChange       string // host change
	Location         string // url router
	PathRewrite      string // url rewrite
	Remark           string // remark
	Scheme           string // http/https/all
	RedirectURL      string // 307
	HttpsJustProxy   bool
	TlsOffload       bool
	AutoSSL          bool
	CertType         string
	CertHash         string
	CertFile         string
	KeyFile          string
	NoStore          bool
	IsClose          bool
	AutoHttps        bool
	AutoCORS         bool
	CompatMode       bool
	Flow             *Flow
	RateLimit        int        // per-direction rate limit (KB/s), 0 means unlimited
	RateIn           *rate.Rate `json:"-"`
	RateOut          *rate.Rate `json:"-"`
	NowConn          int32
	Client           *Client
	TargetIsHttps    bool
	Target           *Target
	UserAuth         *MultiAccount
	MultiAccount     *MultiAccount
	Health           `json:"-"`
	sync.RWMutex
}

func (s *Host) SetRateLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	s.RateLimit = limit
	if s.RateIn == nil {
		s.RateIn = rate.NewRate(int64(limit) * 1024)
	} else {
		s.RateIn.ResetLimit(int64(limit) * 1024)
	}
	if s.RateOut == nil {
		s.RateOut = rate.NewRate(int64(limit) * 1024)
	} else {
		s.RateOut.ResetLimit(int64(limit) * 1024)
	}
	s.RateIn.Start()
	s.RateOut.Start()
}

func (s *Host) Update(h *Host) {
	s.HeaderChange = h.HeaderChange
	s.RespHeaderChange = h.RespHeaderChange
	s.HostChange = h.HostChange
	s.PathRewrite = h.PathRewrite
	s.Remark = h.Remark
	s.RedirectURL = h.RedirectURL
	s.HttpsJustProxy = h.HttpsJustProxy
	s.AutoSSL = h.AutoSSL
	s.CertType = common.GetCertType(h.CertFile)
	s.CertHash = crypt.FNV1a64(h.CertType, h.CertFile, h.KeyFile)
	s.CertFile = h.CertFile
	s.KeyFile = h.KeyFile
	s.AutoHttps = h.AutoHttps
	s.AutoCORS = h.AutoCORS
	s.CompatMode = h.CompatMode
	s.TargetIsHttps = h.TargetIsHttps
	s.Target = h.Target
	s.MultiAccount = h.MultiAccount
	s.RateLimit = h.RateLimit
	if h.RateIn != nil {
		s.RateIn = h.RateIn
	}
	if h.RateOut != nil {
		s.RateOut = h.RateOut
	}
}

func (s *Host) AddConn() {
	atomic.AddInt32(&s.NowConn, 1)
}

func (s *Host) CutConn() {
	atomic.AddInt32(&s.NowConn, -1)
}

type Target struct {
	nowIndex      int
	TargetStr     string
	TargetArr     []string
	LocalProxy    bool
	ProxyProtocol int // 0=off, 1=v1, 2=v2
	sync.RWMutex
}

type MultiAccount struct {
	Content    string
	AccountMap map[string]string // multi account and pwd
}

func GetAccountMap(multiAccount *MultiAccount) map[string]string {
	var accountMap map[string]string
	if multiAccount == nil {
		accountMap = nil
	} else {
		accountMap = multiAccount.AccountMap
	}
	return accountMap
}

func (s *Target) GetRandomTarget() (string, error) {
	// Init TargetArr and filter empty lines
	if s.TargetArr == nil {
		s.TargetStr = strings.ReplaceAll(s.TargetStr, "：", ":")
		normalized := strings.ReplaceAll(s.TargetStr, "\r\n", "\n")
		lines := strings.Split(normalized, "\n")
		for _, v := range lines {
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				s.TargetArr = append(s.TargetArr, trimmed)
			}
		}
	}

	if len(s.TargetArr) == 1 {
		return s.TargetArr[0], nil
	}
	if len(s.TargetArr) == 0 {
		return "", errors.New("all inward-bending targets are offline")
	}

	s.Lock()
	defer s.Unlock()
	if s.nowIndex >= len(s.TargetArr)-1 {
		s.nowIndex = -1
	}
	s.nowIndex++
	return s.TargetArr[s.nowIndex], nil
}

type Glob struct {
	BlackIpList IPBlacklist
	sync.RWMutex
}
