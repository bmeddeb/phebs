package config

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
)

// Storage is the integration adapter's selection. Keep this out of the server
// Config until both backends implement all serving capabilities.
type Storage struct {
	Backend  string
	Postgres *Postgres
}

type Postgres struct {
	Host     string // Absolute private socket directory or one TLS host.
	Port     uint16
	Database string
	MaxConns int32
	RootCA   []byte
	Password string `json:"-" yaml:"-"`
}

// Diagnostics must never print connection material, including on %#v.
func (Postgres) Format(w fmt.State, _ rune) { _, _ = w.Write([]byte("postgresql (redacted)")) }

func (s Storage) Selected() (string, error) {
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
			if len(p.RootCA) != 0 || p.Password != "" {
				return "", errors.New("postgresql socket requires peer authentication")
			}
		} else if strings.ContainsAny(p.Host, "/,@ \t\r\n") || (strings.Contains(p.Host, ":") && net.ParseIP(p.Host) == nil) ||
			len(p.RootCA) == 0 || p.Password == "" {
			return "", errors.New("postgresql requires one TLS host, a trusted root and password")
		}
		return s.Backend, nil
	default:
		return "", errors.New("unknown storage backend")
	}
}
