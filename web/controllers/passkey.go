package controllers

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/server"
)

type PasskeyController struct{ beego.Controller }
type passkeyEntry struct {
	Account    string              `json:"account"`
	ClientID   int                 `json:"client_id"`
	Name       string              `json:"name"`
	Origin     string              `json:"origin"`
	Created    time.Time           `json:"created_at"`
	Credential webauthn.Credential `json:"credential"`
}
type passkeyUser struct {
	account, name string
	credentials   []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { h := sha256.Sum256([]byte(u.account)); return h[:] }
func (u passkeyUser) WebAuthnName() string                       { return u.name }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.name }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

type passkeyFlow struct {
	Session                    webauthn.SessionData
	Account, Origin, Operation string
	Expires                    time.Time
}

var passkeyMu sync.Mutex
var passkeyFlows = map[string]passkeyFlow{}

type passkeyBudget struct {
	count   int
	expires time.Time
}

var passkeyBudgets = map[string]passkeyBudget{}

func passkeyAccount(id int) (passkeyUser, error) {
	if id == 0 {
		return passkeyUser{account: "admin:" + beego.AppConfig.DefaultString("web_username", ""), name: beego.AppConfig.DefaultString("web_username", "Administrator")}, nil
	}
	if !beego.AppConfig.DefaultBool("allow_user_login", false) {
		return passkeyUser{}, errors.New("account disabled")
	}
	c, err := file.GetDb().JsonDb.GetClient(id)
	if err != nil || !c.Status || c.NoDisplay || id <= 0 {
		return passkeyUser{}, errors.New("account disabled")
	}
	h := sha256.Sum256([]byte(c.VerifyKey))
	name := c.WebUserName
	if name == "" {
		name = fmt.Sprintf("Client %d", id)
	}
	return passkeyUser{account: fmt.Sprintf("client:%d:%x", id, h), name: name}, nil
}
func passkeyOrigin(r *http.Request) (string, error) {
	origin := r.Header.Get("Origin")
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return "", errors.New("security keys require HTTPS or localhost")
	}
	configured := strings.TrimRight(beego.AppConfig.DefaultString("passkey_origin", ""), "/")
	if configured != "" {
		if origin != configured {
			return "", errors.New("invalid origin")
		}
	} else if u.Host != r.Host {
		return "", errors.New("invalid origin")
	}
	return origin, nil
}
func passkeyWeb(origin string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	timeout := webauthn.TimeoutConfig{Enforce: true, Timeout: 5 * time.Minute, TimeoutUVD: 5 * time.Minute}
	return webauthn.New(&webauthn.Config{RPDisplayName: "NPS", RPID: u.Hostname(), RPOrigins: []string{origin}, AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired}, Timeouts: webauthn.TimeoutsConfig{Login: timeout, Registration: timeout}})
}
func readPasskeys(path string) ([]passkeyEntry, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []passkeyEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []passkeyEntry
	err = json.Unmarshal(data, &entries)
	return entries, err
}
func savePasskeys(path string, entries []passkeyEntry) error {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".passkeys-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Handle deliberately accepts only browser session authentication for key management.
// The mutex serializes challenge consumption, credential updates and revocation.
func (s *PasskeyController) Handle() {
	if s.Ctx.Request.Method != http.MethodPost {
		s.CustomAbort(405, "POST required")
		return
	}
	origin, err := passkeyOrigin(s.Ctx.Request)
	if err != nil {
		s.replyPasskey(nil, err)
		return
	}
	web, err := passkeyWeb(origin)
	if err != nil {
		s.replyPasskey(nil, err)
		return
	}
	s.Ctx.Request.Body = http.MaxBytesReader(s.Ctx.ResponseWriter, s.Ctx.Request.Body, 64<<10)
	var input struct {
		Operation  string          `json:"operation"`
		Name       string          `json:"name"`
		ID         string          `json:"id"`
		Credential json.RawMessage `json:"credential"`
	}
	if err = json.NewDecoder(s.Ctx.Request.Body).Decode(&input); err != nil {
		s.replyPasskey(nil, errors.New("invalid request"))
		return
	}
	passkeyMu.Lock()
	defer passkeyMu.Unlock()
	now := time.Now()
	for k, v := range passkeyFlows {
		if now.After(v.Expires) {
			delete(passkeyFlows, k)
		}
	}
	path := filepath.Join(common.GetRunPath(), "conf", "passkeys.json")
	entries, err := readPasskeys(path)
	if err != nil {
		s.replyPasskey(nil, errors.New("unable to read security keys"))
		return
	}
	login := input.Operation == "login_begin" || input.Operation == "login_finish"
	var user passkeyUser
	clientID := 0
	if !login {
		if s.GetSession("auth") != true {
			s.replyPasskey(nil, errors.New("authentication required"))
			return
		}
		if s.GetSession("isAdmin") != true {
			var ok bool
			clientID, ok = s.GetSession("clientId").(int)
			if !ok || clientID <= 0 {
				s.replyPasskey(nil, errors.New("authentication required"))
				return
			}
		}
		user, err = passkeyAccount(clientID)
		if err != nil {
			s.replyPasskey(nil, err)
			return
		}
		for _, e := range entries {
			if e.Account == user.account && e.Origin == origin {
				user.credentials = append(user.credentials, e.Credential)
			}
		}
	}
	ip, _, _ := net.SplitHostPort(s.Ctx.Request.RemoteAddr)
	httpOnlyPass := beego.AppConfig.DefaultString("x_nps_http_only", "")
	if (beego.AppConfig.DefaultBool("allow_x_real_ip", false) && common.IsTrustedProxy(beego.AppConfig.DefaultString("trusted_proxy_ips", "127.0.0.1"), ip)) || (httpOnlyPass != "" && s.Ctx.Request.Header.Get("X-NPS-Http-Only") == httpOnlyPass) {
		if realIP := s.Ctx.Request.Header.Get("X-Real-IP"); realIP != "" {
			ip = realIP
		}
	}
	if login && IsLoginBan(ip, IpBanTime) {
		s.replyPasskey(nil, errors.New("too many login attempts"))
		return
	}
	switch input.Operation {
	case "list":
		items := []map[string]interface{}{}
		for _, e := range entries {
			if e.Account == user.account && e.Origin == origin {
				items = append(items, map[string]interface{}{"id": base64.RawURLEncoding.EncodeToString(e.Credential.ID), "name": e.Name, "created_at": e.Created})
			}
		}
		s.replyPasskey(map[string]interface{}{"items": items}, nil)
	case "delete":
		found := false
		kept := []passkeyEntry{}
		for _, e := range entries {
			if e.Account == user.account && e.Origin == origin && base64.RawURLEncoding.EncodeToString(e.Credential.ID) == input.ID {
				found = true
			} else {
				kept = append(kept, e)
			}
		}
		if !found {
			s.replyPasskey(nil, errors.New("security key not found"))
			return
		}
		s.replyPasskey(nil, savePasskeys(path, kept))
	case "register_begin", "login_begin":
		for key, budget := range passkeyBudgets {
			if now.After(budget.expires) {
				delete(passkeyBudgets, key)
			}
		}
		budget := passkeyBudgets[ip]
		if budget.count >= 30 || (budget.count == 0 && len(passkeyBudgets) >= 4096) {
			s.replyPasskey(nil, errors.New("too many login attempts"))
			return
		}
		if budget.count == 0 {
			budget.expires = now.Add(time.Minute)
		}
		budget.count++
		passkeyBudgets[ip] = budget
		if len(passkeyFlows) >= 4096 {
			s.replyPasskey(nil, errors.New("too many pending requests"))
			return
		}
		var options interface{}
		var session *webauthn.SessionData
		if login {
			options, session, err = web.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
		} else {
			if len(user.credentials) >= 20 {
				s.replyPasskey(nil, errors.New("security key limit reached"))
				return
			}
			exclusions := []protocol.CredentialDescriptor{}
			for _, c := range user.credentials {
				exclusions = append(exclusions, c.Descriptor())
			}
			options, session, err = web.BeginRegistration(user, webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired), webauthn.WithExclusions(exclusions))
		}
		if err != nil {
			s.replyPasskey(nil, err)
			return
		}
		if old, ok := s.GetSession("passkey_flow").(string); ok {
			delete(passkeyFlows, old)
		}
		token := rand.Text()
		s.SetSession("passkey_flow", token)
		passkeyFlows[token] = passkeyFlow{Session: *session, Account: user.account, Origin: origin, Operation: strings.TrimSuffix(input.Operation, "_begin"), Expires: now.Add(5 * time.Minute)}
		s.replyPasskey(map[string]interface{}{"options": options}, nil)
	case "register_finish", "login_finish":
		token, _ := s.GetSession("passkey_flow").(string)
		flow, ok := passkeyFlows[token]
		delete(passkeyFlows, token)
		s.DelSession("passkey_flow")
		if !ok || flow.Origin != origin || flow.Operation != strings.TrimSuffix(input.Operation, "_finish") || (!login && flow.Account != user.account) {
			s.replyPasskey(nil, errors.New("security key challenge expired"))
			return
		}
		if !login {
			parsed, e := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(input.Credential))
			if e != nil {
				s.replyPasskey(nil, errors.New("security key verification failed"))
				return
			}
			credential, e := web.CreateCredential(user, flow.Session, parsed)
			if e != nil {
				s.replyPasskey(nil, errors.New("security key verification failed"))
				return
			}
			for _, entry := range entries {
				if bytes.Equal(entry.Credential.ID, credential.ID) {
					s.replyPasskey(nil, errors.New("security key already registered"))
					return
				}
			}
			name := strings.TrimSpace(input.Name)
			if name == "" {
				name = "Security key"
			}
			if len(name) > 128 {
				s.replyPasskey(nil, errors.New("name too long"))
				return
			}
			entries = append(entries, passkeyEntry{Account: user.account, ClientID: clientID, Name: name, Origin: origin, Created: now, Credential: *credential})
			s.replyPasskey(nil, savePasskeys(path, entries))
			return
		}
		parsed, e := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(input.Credential))
		if e != nil {
			IfLoginFail(ip, true)
			s.replyPasskey(nil, errors.New("security key verification failed"))
			return
		}
		selected := -1
		_, credential, e := web.ValidatePasskeyLogin(func(id, handle []byte) (webauthn.User, error) {
			for i, entry := range entries {
				if entry.Origin != origin || !bytes.Equal(entry.Credential.ID, id) {
					continue
				}
				u, err := passkeyAccount(entry.ClientID)
				if err != nil || u.account != entry.Account || !bytes.Equal(u.WebAuthnID(), handle) {
					break
				}
				selected = i
				u.credentials = []webauthn.Credential{entry.Credential}
				return u, nil
			}
			return nil, errors.New("unknown security key")
		}, flow.Session, parsed)
		if e != nil || selected < 0 || credential.Authenticator.CloneWarning {
			IfLoginFail(ip, true)
			s.replyPasskey(nil, errors.New("security key verification failed"))
			return
		}
		entries[selected].Credential = *credential
		if err = savePasskeys(path, entries); err != nil {
			s.replyPasskey(nil, err)
			return
		}
		entry := entries[selected]
		if err = s.SessionRegenerateID(); err != nil {
			s.replyPasskey(nil, errors.New("unable to create login session"))
			return
		}
		s.SetSession("auth", true)
		s.SetSession("isAdmin", entry.ClientID == 0)
		s.DelSession("clientId")
		s.DelSession("username")
		s.DelSession("login_nonce")
		if entry.ClientID > 0 {
			u, _ := passkeyAccount(entry.ClientID)
			s.SetSession("clientId", entry.ClientID)
			s.SetSession("username", u.name)
		} else if server.Bridge != nil {
			server.Bridge.Register.Store(common.GetIpByAddr(ip), now.Add(2*time.Hour))
		}
		loginRecord.Delete(ip)
		s.replyPasskey(nil, nil)
	default:
		s.replyPasskey(nil, errors.New("invalid operation"))
	}
}
func (s *PasskeyController) replyPasskey(data map[string]interface{}, err error) {
	if data == nil {
		data = map[string]interface{}{}
	}
	data["status"] = 1
	if err != nil {
		data = map[string]interface{}{"status": 0, "msg": err.Error()}
	}
	s.Ctx.Output.Header("Cache-Control", "no-store")
	s.Data["json"] = data
	s.ServeJSON()
}
