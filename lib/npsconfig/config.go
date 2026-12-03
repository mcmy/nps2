// Package npsconfig loads the server INI file once at startup. Signal reloads
// publish a new INI snapshot without replacing Beego's live router/config.
package npsconfig

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/beego/beego/v2/core/config"
	beego "github.com/beego/beego/v2/server/web"
)

type iniAdapter struct{ config.IniConfig }

type snapshot struct {
	config.BaseConfiger
	current atomic.Pointer[config.IniConfigContainer]
	file    string
}

var active atomic.Pointer[snapshot]
var loadMu sync.Mutex

func init() { config.Register("nps-ini", new(iniAdapter)) }

// File selects the INI before loading it, so an invalid or unreadable file
// cannot cause NPS to start using a different set of credentials and ports.
func File(explicitDir, runDir, executableDir string) string {
	if explicitDir != "" {
		return filepath.Join(explicitDir, "conf", "nps.conf")
	}
	candidate := filepath.Join(runDir, "conf", "nps.conf")
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return filepath.Join(executableDir, "conf", "nps.conf")
	}
	return candidate
}

func Load(file string) error {
	loadMu.Lock()
	defer loadMu.Unlock()
	err := beego.LoadAppConfig("nps-ini", file)
	if err != nil {
		active.Store(nil)
	}
	return err
}

func (a *iniAdapter) Parse(file string) (config.Configer, error) {
	raw, err := a.IniConfig.Parse(file)
	if err != nil {
		return nil, err
	}
	s := &snapshot{file: file}
	s.current.Store(raw.(*config.IniConfigContainer))
	s.BaseConfiger = config.NewBaseConfiger(func(_ context.Context, key string) (string, error) { return s.current.Load().String(key) })
	active.Store(s)
	return s, nil
}

func (s *snapshot) Set(key, value string) error { return s.current.Load().Set(key, value) }
func (s *snapshot) DIY(key string) (any, error) { return s.current.Load().DIY(key) }
func (s *snapshot) GetSection(key string) (map[string]string, error) {
	return s.current.Load().GetSection(key)
}
func (s *snapshot) SaveConfigFile(file string) error { return s.current.Load().SaveConfigFile(file) }
func (s *snapshot) Unmarshaler(key string, obj any, opts ...config.DecodeOption) error {
	return s.current.Load().Unmarshaler(key, obj, opts...)
}

func Reload() error {
	loadMu.Lock()
	defer loadMu.Unlock()
	s := active.Load()
	if s == nil {
		return fmt.Errorf("NPS configuration has not been loaded")
	}
	cfg, err := config.NewConfig("ini", s.file)
	if err != nil {
		return fmt.Errorf("%s: %w", s.file, err)
	}
	// These options configure framework services at boot. A change needs a
	// restart, so keep the entire previous snapshot on an incompatible reload.
	var framework beego.Config
	if err := cfg.Unmarshaler("", &framework); err != nil {
		return fmt.Errorf("%s: %w", s.file, err)
	}
	old := s.current.Load()
	var previousFramework beego.Config
	if err := old.Unmarshaler("", &previousFramework); err != nil {
		return fmt.Errorf("%s: %w", s.file, err)
	}
	if !maps.Equal(previousFramework.Log.Outputs, framework.Log.Outputs) {
		return fmt.Errorf("%s: log outputs changed; restart required", s.file)
	}
	for _, key := range []string{"LogOutputs", beego.BConfig.RunMode + "::LogOutputs"} {
		if old.DefaultString(key, "") != cfg.DefaultString(key, "") {
			return fmt.Errorf("%s: LogOutputs changed; restart required", s.file)
		}
	}
	s.current.Store(cfg.(*config.IniConfigContainer))
	return nil
}
