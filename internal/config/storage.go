package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Storage is selected once at boot. Omission preserves the local profile.
type Storage struct {
	Backend  string    `yaml:"backend"`
	Postgres *Postgres `yaml:"postgresql,omitempty" json:"-"`
}

type Postgres struct {
	Host        string `yaml:"host"` // Absolute private socket directory or one TLS host.
	Port        uint16 `yaml:"port"`
	Database    string `yaml:"database"`
	MaxConns    int32  `yaml:"max_conns"`
	RootCAFile  string `yaml:"root_ca_file,omitempty" json:"-"`
	PasswordEnv string `yaml:"password_env,omitempty" json:"-"`
	RootCA      []byte `yaml:"-" json:"-"`
	Password    string `json:"-" yaml:"-"`
}

// Diagnostics must never print connection material, including on %#v.
func (Postgres) Format(w fmt.State, _ rune) { _, _ = w.Write([]byte("postgresql (redacted)")) }

func (s Storage) Selected() (string, error) {
	return s.selected(false)
}

func (s Storage) validateServer() error {
	_, err := s.selected(true)
	return err
}

func (s Storage) selected(references bool) (string, error) {
	switch s.Backend {
	case "", "surrealdb":
		if s.Postgres != nil {
			return "", errors.New("postgresql settings require explicit backend selection")
		}
		return "surrealdb", nil
	case "postgresql":
		p := s.Postgres
		if p == nil || p.Port == 0 || p.MaxConns < 1 || p.MaxConns > 64 || strings.TrimSpace(p.Database) == "" ||
			strings.ContainsRune(p.Database, 0) || p.Host == "" || strings.ContainsRune(p.Host, 0) {
			return "", errors.New("postgresql requires host, port, database and 1 to 64 connections")
		}
		if filepath.IsAbs(p.Host) {
			if len(p.RootCA) != 0 || p.Password != "" || p.PasswordEnv != "" || p.RootCAFile != "" || filepath.Clean(p.Host) != p.Host {
				return "", errors.New("postgresql socket requires peer authentication")
			}
		} else if strings.ContainsAny(p.Host, "/,@ \t\r\n") || (strings.Contains(p.Host, ":") && net.ParseIP(p.Host) == nil) ||
			references && (!filepath.IsAbs(p.RootCAFile) || p.PasswordEnv == "" || strings.ContainsAny(p.PasswordEnv, "= \t\n\r\x00")) ||
			!references && (len(p.RootCA) == 0 || p.Password == "") {
			return "", errors.New("postgresql requires one TLS host, a trusted root and password")
		}
		return s.Backend, nil
	default:
		return "", errors.New("unknown storage backend")
	}
}

// ResolveServer reads credentials only for the active server. The config,
// its snapshots and diffs retain references only.
func (s Storage) ResolveServer() (Storage, error) {
	if err := s.validateServer(); err != nil {
		return Storage{}, err
	}
	if s.Postgres == nil || filepath.IsAbs(s.Postgres.Host) {
		return s, nil
	}
	p := *s.Postgres
	p.Password = os.Getenv(p.PasswordEnv)
	if p.Password == "" {
		return Storage{}, errors.New("missing postgresql password")
	}
	badCA := errors.New("cannot load postgresql trust root")
	info, err := os.Stat(p.RootCAFile)
	const maxCA = 1 << 20
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCA {
		return Storage{}, badCA
	}
	f, err := os.Open(p.RootCAFile)
	if err != nil {
		return Storage{}, badCA
	}
	defer func() { _ = f.Close() }()
	p.RootCA, err = io.ReadAll(io.LimitReader(f, maxCA+1))
	if err != nil || len(p.RootCA) == 0 || len(p.RootCA) > maxCA {
		return Storage{}, badCA
	}
	s.Postgres = &p
	return s, nil
}
