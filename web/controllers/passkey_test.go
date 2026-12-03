package controllers

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	beegoctx "github.com/beego/beego/v2/server/web/context"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/fxamacker/cbor/v2"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
)

func TestPasskeyOrigin(t *testing.T) {
	old := beego.AppConfig.DefaultString("passkey_origin", "")
	defer beego.AppConfig.Set("passkey_origin", old)
	beego.AppConfig.Set("passkey_origin", "")
	for _, tt := range []struct {
		origin, host string
		valid        bool
	}{
		{"https://nps.example", "nps.example", true}, {"http://localhost:8080", "localhost:8080", true},
		{"http://nps.example", "nps.example", false}, {"https://evil.example", "nps.example", false},
		{"", "nps.example", false}, {"https://nps.example/path", "nps.example", false},
	} {
		r := httptest.NewRequest("POST", "http://"+tt.host+"/security/keys", nil)
		r.Header.Set("Origin", tt.origin)
		_, err := passkeyOrigin(r)
		if (err == nil) != tt.valid {
			t.Errorf("origin %q: %v", tt.origin, err)
		}
	}
	beego.AppConfig.Set("passkey_origin", "https://public.example:8443")
	r := httptest.NewRequest("POST", "http://internal/security/keys", nil)
	r.Header.Set("Origin", "https://public.example:8443")
	if _, err := passkeyOrigin(r); err != nil {
		t.Fatal(err)
	}
}

func TestPasskeyCeremonies(t *testing.T) {
	// Exercise real WebAuthn signatures, persisted credentials and browser sessions.
	oldPath := common.ConfPath
	common.ConfPath = t.TempDir()
	defer func() { common.ConfPath = oldPath }()
	os.MkdirAll(filepath.Join(common.ConfPath, "conf"), 0700)
	db := file.GetDb()
	oldDB := db.JsonDb
	db.JsonDb = file.NewJsonDb(common.ConfPath)
	defer func() { db.JsonDb = oldDB }()
	oldSessions := beego.GlobalSessions
	defer func() { beego.GlobalSessions = oldSessions }()
	manager, err := session.NewManager("memory", &session.ManagerConfig{CookieName: "passkeytest", Gclifetime: 3600, Maxlifetime: 3600, EnableSetCookie: true})
	if err != nil {
		t.Fatal(err)
	}
	beego.GlobalSessions = manager
	for key, value := range map[string]string{"passkey_origin": "https://nps.example", "web_username": "admin-test", "allow_user_login": "true"} {
		old := beego.AppConfig.DefaultString(key, "")
		defer beego.AppConfig.Set(key, old)
		beego.AppConfig.Set(key, value)
	}
	passkeyFlows = map[string]passkeyFlow{}
	passkeyBudgets = map[string]passkeyBudget{}
	RemoveAllLoginBan()
	defer RemoveAllLoginBan()
	newSession := func() session.Store {
		r := httptest.NewRequest("POST", "https://nps.example", nil)
		store, e := manager.SessionStart(httptest.NewRecorder(), r)
		if e != nil {
			t.Fatal(e)
		}
		return store
	}
	call := func(store session.Store, body map[string]interface{}) (map[string]interface{}, session.Store) {
		data, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "https://nps.example/security/keys", strings.NewReader(string(data)))
		r.Header.Set("Origin", "https://nps.example")
		r.RemoteAddr = "192.0.2.99:1234"
		w := httptest.NewRecorder()
		ctx := beegoctx.NewContext()
		ctx.Reset(w, r)
		ctx.Input.CruSession = store
		c := &PasskeyController{}
		c.Init(ctx, "PasskeyController", "Handle", nil)
		c.CruSession = store
		c.Handle()
		var result map[string]interface{}
		if e := json.Unmarshal(w.Body.Bytes(), &result); e != nil {
			t.Fatalf("%s: %v", w.Body.String(), e)
		}
		return result, c.CruSession
	}
	expect := func(result map[string]interface{}, success bool) {
		t.Helper()
		if (result["status"] == float64(1)) != success {
			t.Fatalf("unexpected response: %#v", result)
		}
	}
	sessionCtx := context.Background()
	admin := newSession()
	admin.Set(sessionCtx, "auth", true)
	admin.Set(sessionCtx, "isAdmin", true)
	anon := newSession()
	result, _ := call(anon, map[string]interface{}{"operation": "register_begin"})
	expect(result, false)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := []byte("synthetic-credential-id")
	cose, _ := cbor.Marshal(map[int]interface{}{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	enc := base64.RawURLEncoding.EncodeToString
	rp := sha256.Sum256([]byte("nps.example"))
	result, _ = call(admin, map[string]interface{}{"operation": "register_begin"})
	expect(result, true)
	options := result["options"].(map[string]interface{})["publicKey"].(map[string]interface{})
	selection := options["authenticatorSelection"].(map[string]interface{})
	if selection["residentKey"] != "required" || selection["userVerification"] != "required" {
		t.Fatal(selection)
	}
	challenge := options["challenge"].(string)
	clientData, _ := json.Marshal(map[string]interface{}{"type": "webauthn.create", "challenge": challenge, "origin": "https://nps.example"})
	authData := append(append([]byte{}, rp[:]...), 0x45, 0, 0, 0, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(id)))
	authData = append(authData, id...)
	authData = append(authData, cose...)
	att, _ := cbor.Marshal(map[string]interface{}{"fmt": "none", "authData": authData, "attStmt": map[string]interface{}{}})
	credential := map[string]interface{}{"id": enc(id), "rawId": enc(id), "type": "public-key", "response": map[string]interface{}{"clientDataJSON": enc(clientData), "attestationObject": enc(att), "transports": []string{"usb"}}}
	result, _ = call(admin, map[string]interface{}{"operation": "register_finish", "name": "Test key", "credential": credential})
	expect(result, true)
	result, _ = call(admin, map[string]interface{}{"operation": "register_finish", "credential": credential})
	expect(result, false)
	path := filepath.Join(common.ConfPath, "conf", "passkeys.json")
	entries, e := readPasskeys(path)
	if e != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, e)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	// A separate client cannot list or revoke the administrator's credential.
	db.JsonDb.Clients.Store(1, &file.Client{Id: 1, Status: true, VerifyKey: "synthetic-client", WebUserName: "client"})
	c, _ := db.JsonDb.GetClient(1)
	originalUser, e := passkeyAccount(1)
	if e != nil {
		t.Fatal(e)
	}
	c.Status = false
	if _, e := passkeyAccount(1); e == nil {
		t.Fatal("disabled client accepted")
	}
	c.Status = true
	c.NoDisplay = true
	if _, e := passkeyAccount(1); e == nil {
		t.Fatal("hidden client accepted")
	}
	c.NoDisplay = false
	beego.AppConfig.Set("allow_user_login", "false")
	if _, e := passkeyAccount(1); e == nil {
		t.Fatal("login-disabled client accepted")
	}
	beego.AppConfig.Set("allow_user_login", "true")
	c.VerifyKey = "rotated-key"
	rotatedUser, e := passkeyAccount(1)
	if e != nil || originalUser.account == rotatedUser.account {
		t.Fatal("client key rotation retained identity")
	}
	c.VerifyKey = "synthetic-client"
	client := newSession()
	client.Set(sessionCtx, "auth", true)
	client.Set(sessionCtx, "isAdmin", false)
	client.Set(sessionCtx, "clientId", 1)
	result, _ = call(client, map[string]interface{}{"operation": "list"})
	expect(result, true)
	if len(result["items"].([]interface{})) != 0 {
		t.Fatal(result)
	}
	result, _ = call(client, map[string]interface{}{"operation": "delete", "id": enc(id)})
	expect(result, false)
	// Sign a discoverable assertion without supplying any account or password.
	assertion := func(store session.Store, origin string, flags byte) map[string]interface{} {
		t.Helper()
		begin, _ := call(store, map[string]interface{}{"operation": "login_begin"})
		expect(begin, true)
		token := store.Get(sessionCtx, "passkey_flow").(string)
		flow := passkeyFlows[token]
		cd, _ := json.Marshal(map[string]interface{}{"type": "webauthn.get", "challenge": flow.Session.Challenge, "origin": origin})
		ad := append(append([]byte{}, rp[:]...), flags, 0, 0, 0, 1)
		hash := sha256.Sum256(cd)
		message := append(append([]byte{}, ad...), hash[:]...)
		digest := sha256.Sum256(message)
		sig, _ := ecdsa.SignASN1(rand.Reader, key, digest[:])
		u, _ := passkeyAccount(0)
		return map[string]interface{}{"id": enc(id), "rawId": enc(id), "type": "public-key", "response": map[string]interface{}{"clientDataJSON": enc(cd), "authenticatorData": enc(ad), "signature": enc(sig), "userHandle": enc(u.WebAuthnID())}}
	}
	credential = assertion(anon, "https://evil.example", 0x05)
	result, _ = call(anon, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	RemoveAllLoginBan()
	credential = assertion(anon, "https://nps.example", 0x01)
	result, _ = call(anon, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	RemoveAllLoginBan()
	credential = assertion(anon, "https://nps.example", 0x05)
	// Another browser cannot consume this browser's challenge.
	other := newSession()
	result, _ = call(other, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	result, loggedIn := call(anon, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, true)
	if loggedIn.Get(sessionCtx, "auth") != true || loggedIn.Get(sessionCtx, "isAdmin") != true || loggedIn.SessionID(sessionCtx) == anon.SessionID(sessionCtx) {
		t.Fatal("login session not established or rotated")
	}
	result, _ = call(anon, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	credential = assertion(other, "https://nps.example", 0x05)
	result, _ = call(admin, map[string]interface{}{"operation": "delete", "id": enc(id)})
	expect(result, true)
	result, _ = call(other, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	RemoveAllLoginBan()
	result, _ = call(other, map[string]interface{}{"operation": "login_begin"})
	expect(result, true)
	token := other.Get(sessionCtx, "passkey_flow").(string)
	flow := passkeyFlows[token]
	flow.Expires = time.Now().Add(-time.Second)
	passkeyFlows[token] = flow
	result, _ = call(other, map[string]interface{}{"operation": "login_finish", "credential": credential})
	expect(result, false)
	// Exercise Beego routing as well: JSON bodies and browser session cookies.
	cfg := *beego.BConfig
	cfg.WebConfig.Session.SessionOn = true
	router := beego.NewControllerRegisterWithCfg(&cfg)
	controller := &PasskeyController{}
	router.Add("/nps/security/keys", controller, beego.WithRouterMethods(controller, "post:Handle"))
	req := httptest.NewRequest("POST", "https://nps.example/nps/security/keys", strings.NewReader(`{"operation":"login_begin"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://nps.example")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	var routed map[string]interface{}
	if e := json.Unmarshal(recorder.Body.Bytes(), &routed); e != nil {
		t.Fatalf("routed response: %s (%v)", recorder.Body.String(), e)
	}
	expect(routed, true)
	// Corrupt files fail closed rather than overwriting stored keys.
	os.WriteFile(path, []byte("corrupt"), 0600)
	result, _ = call(admin, map[string]interface{}{"operation": "list"})
	expect(result, false)
}
