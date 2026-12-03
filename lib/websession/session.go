package websession

import (
	"context"
	"errors"
	"hash/maphash"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
)

var fileProviderName = sync.OnceValues(func() (string, error) {
	provider, err := session.GetProvider("file")
	if err != nil {
		return "", err
	}
	const name = "nps-file"
	session.Register(name, fileProvider{provider})
	return name, nil
})

// FileProviderName registers a variant of Beego's file provider that uses a
// versioned subdirectory and only writes to existing files on release.
func FileProviderName() (string, error) {
	return fileProviderName()
}

type fileProvider struct{ session.Provider }

func (p fileProvider) SessionInit(ctx context.Context, maxLifetime int64, savePath string) error {
	// Older releases stored sessions directly under savePath. Keep reads and
	// garbage collection in a separate directory so those sessions stay invalid.
	currentPath := filepath.Join(savePath, "nps-session-v2")
	if err := os.MkdirAll(currentPath, 0o700); err != nil {
		return err
	}
	return p.Provider.SessionInit(ctx, maxLifetime, currentPath)
}

func (p fileProvider) SessionRead(ctx context.Context, sid string) (session.Store, error) {
	store, err := p.Provider.SessionRead(ctx, sid)
	if err != nil {
		return nil, err
	}
	return existingFileStore{store}, nil
}

func (p fileProvider) SessionRegenerate(ctx context.Context, oldSID, newSID string) (session.Store, error) {
	store, err := p.Provider.SessionRegenerate(ctx, oldSID, newSID)
	if err != nil {
		return nil, err
	}
	return existingFileStore{store}, nil
}

type existingFileStore struct{ session.Store }

func (s existingFileStore) SessionRelease(ctx context.Context, w http.ResponseWriter) {
	// An in-flight request must not recreate a file removed by logout.
	s.SessionReleaseIfPresent(ctx, w)
}

// ProtectFileRequests serializes requests using the same file session. A request
// that loaded its own copy of a file session must finish writing it before a
// concurrent logout deletes the file.
func ProtectFileRequests(handler http.Handler, config *session.ManagerConfig) http.Handler {
	const stripes = 256
	var locks [stripes]sync.Mutex
	var formLock sync.RWMutex
	seed := maphash.MakeSeed()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sid, fromCookie := cookieSessionID(r, config.CookieName)
		if !fromCookie && config.EnableSidInURLQuery {
			if sessionIDMayBeInForm(r) {
				// Beego applies its body limits before reading the form value.
				formLock.Lock()
				defer formLock.Unlock()
				handler.ServeHTTP(w, r)
				return
			}
			sid = r.URL.Query().Get(config.CookieName)
		}
		if !fromCookie && sid == "" && config.EnableSidInHTTPHeader {
			sid = r.Header.Get(config.SessionNameInHTTPHeader)
		}
		if config.EnableSidInURLQuery {
			formLock.RLock()
			defer formLock.RUnlock()
		}
		if sid != "" {
			// File names can be case-insensitive on the deployment filesystem.
			lock := &locks[maphash.String(seed, strings.ToLower(sid))%stripes]
			lock.Lock()
			defer lock.Unlock()
		}
		handler.ServeHTTP(w, r)
	})
}

func sessionIDMayBeInForm(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return false
	}
	contentType := r.Header.Get("Content-Type")
	if strings.Contains(contentType, "multipart/form-data") {
		return true
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return strings.HasPrefix(contentType, "application/x-www-form-urlencoded")
	}
	return false
}

func cookieSessionID(r *http.Request, name string) (string, bool) {
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	sid, _ := url.QueryUnescape(cookie.Value)
	return sid, true
}

// Destroy clears the session and revokes its actual ID even when Beego read it
// from a header or query parameter. Beego's manager also expires browser cookies.
func Destroy(c *beego.Controller) error {
	ctx := c.Ctx.Request.Context()
	store := c.StartSession()
	sid := store.SessionID(ctx)
	if err := c.DestroySession(); err != nil {
		return err
	}
	provider := beego.GlobalSessions.GetProvider()
	switch provider.(type) {
	case *session.MemProvider, *session.FileProvider, fileProvider:
		exists, err := provider.SessionExist(ctx, sid)
		if err != nil || !exists {
			return err
		}
		if err := provider.SessionDestroy(ctx, sid); err != nil {
			return err
		}
		exists, err = provider.SessionExist(ctx, sid)
		if err != nil {
			return err
		}
		if exists {
			store.SessionReleaseIfPresent(ctx, c.Ctx.ResponseWriter)
			return errors.New("session could not be removed")
		}
	}
	return nil
}
