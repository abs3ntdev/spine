package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

const (
	defaultListenAddr        = ":8080"
	defaultDatabaseSchema    = "public"
	defaultLibraryDir        = "./data/library"
	defaultCoversDir         = "./data/covers"
	defaultCacheDir          = "./data/cache"
	defaultSessionTTLHours   = 720
	defaultHardcoverEndpoint = "https://api.hardcover.app/v1/graphql"
	defaultQBitCategory      = "books"
)

// Config holds the runtime configuration for spine.
type Config struct {
	ListenAddr     string            `koanf:"listen_addr" validate:"required"`
	PublicBaseURL  string            `koanf:"public_base_url"`
	DatabaseURL    string            `koanf:"database_url" validate:"required"`
	DatabaseSchema string            `koanf:"database_schema" validate:"required"`
	LibraryDir     string            `koanf:"library_dir" validate:"required"`
	CoversDir      string            `koanf:"covers_dir" validate:"required"`
	CacheDir       string            `koanf:"cache_dir" validate:"required"`
	SecretKey      string            `koanf:"secret_key"`
	Auth           AuthConfig        `koanf:"auth"`
	Hardcover      HardcoverConfig   `koanf:"hardcover"`
	Prowlarr       ProwlarrConfig    `koanf:"prowlarr"`
	QBittorrent    QBittorrentConfig `koanf:"qbittorrent"`
}

// AuthConfig controls cookie/session settings and optional initial admin bootstrap.
type AuthConfig struct {
	CookieSecure      bool   `koanf:"cookie_secure"`
	SessionTTLHours   int    `koanf:"session_ttl_hours" validate:"gt=0"`
	BootstrapUsername string `koanf:"bootstrap_username"`
	BootstrapPassword string `koanf:"bootstrap_password"`
}

// HardcoverConfig configures the Hardcover GraphQL API client.
type HardcoverConfig struct {
	DefaultToken string `koanf:"default_token"`
	Endpoint     string `koanf:"endpoint" validate:"required,url"`
}

// ProwlarrConfig configures the Prowlarr release search client.
type ProwlarrConfig struct {
	URL        string `koanf:"url"`
	APIKey     string `koanf:"api_key"`
	IndexerIDs []int  `koanf:"indexer_ids"`
}

// PathMap maps a remote qBittorrent directory prefix to a local filesystem path.
type PathMap struct {
	Remote string `koanf:"remote"`
	Local  string `koanf:"local"`
}

// QBittorrentConfig configures the qBittorrent download client.
type QBittorrentConfig struct {
	URL      string    `koanf:"url"`
	APIKey   string    `koanf:"api_key"`
	Username string    `koanf:"username"`
	Password string    `koanf:"password"`
	Category string    `koanf:"category"`
	PathMaps []PathMap `koanf:"path_maps"`
}

var sectionPrefixes = []string{
	"auth_",
	"hardcover_",
	"prowlarr_",
	"qbittorrent_",
}

// Load reads configuration from defaults, an optional YAML file referenced by SPINE_CONFIG,
// and SPINE_* environment variables (highest precedence).
func Load() (*Config, error) {
	cfg := defaultConfig()
	k := koanf.New(".")

	if cfgPath := strings.TrimSpace(os.Getenv("SPINE_CONFIG")); cfgPath != "" {
		if err := k.Load(file.Provider(cfgPath), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("load config file %q: %w", cfgPath, err)
		}
	}

	var envParseErr error
	err := k.Load(env.Provider(".", env.Opt{
		Prefix: "SPINE_",
		TransformFunc: func(rawKey, rawVal string) (string, any) {
			trimmedVal := strings.TrimSpace(rawVal)
			if trimmedVal == "" {
				return "", nil
			}

			key := strings.ToLower(strings.TrimPrefix(rawKey, "SPINE_"))
			if key == "" || key == "config" {
				return "", nil
			}

			key = envKeyToKoanfKey(key)

			switch key {
			case "prowlarr.indexer_ids":
				ids, err := parseIntSlice(trimmedVal)
				if err != nil {
					envParseErr = fmt.Errorf("parse %s: %w", rawKey, err)
					return "", nil
				}
				return key, ids
			case "qbittorrent.path_maps":
				maps, err := ParsePathMaps(trimmedVal)
				if err != nil {
					envParseErr = fmt.Errorf("parse %s: %w", rawKey, err)
					return "", nil
				}
				return key, maps
			default:
				return key, rawVal
			}
		},
	}), nil)
	if err != nil {
		return nil, fmt.Errorf("load env config: %w", err)
	}
	if envParseErr != nil {
		return nil, envParseErr
	}

	decoderCfg := &mapstructure.DecoderConfig{
		Result:           cfg,
		TagName:          "koanf",
		WeaklyTypedInput: true,
	}
	if err := k.UnmarshalWithConf("", cfg, koanf.UnmarshalConf{
		Tag:           "koanf",
		DecoderConfig: decoderCfg,
	}); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	if strings.TrimSpace(cfg.SecretKey) == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, fmt.Errorf("generate ephemeral secret key: %w", err)
		}
		cfg.SecretKey = hex.EncodeToString(b)
		slog.Warn("SPINE_SECRET_KEY is not set; generated an ephemeral dev key — encrypted user Hardcover tokens will not survive restarts")
	}

	cfg.PublicBaseURL = strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")

	validate := validator.New(validator.WithRequiredStructEnabled())
	if err := validate.Struct(cfg); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}

	return cfg, nil
}

// ParsePathMaps parses a comma-separated list of "remote=local" path mappings
// (such as SPINE_QBITTORRENT_PATH_MAPS="remote1=local1,remote2=local2").
func ParsePathMaps(raw string) ([]PathMap, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	parts := strings.Split(raw, ",")
	result := make([]PathMap, 0, len(parts))
	for _, entry := range parts {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		remote, local, ok := strings.Cut(entry, "=")
		remote = strings.TrimSpace(remote)
		local = strings.TrimSpace(local)
		if !ok || remote == "" || local == "" {
			return nil, fmt.Errorf("invalid path map entry %q (expected remote=local)", entry)
		}
		result = append(result, PathMap{
			Remote: remote,
			Local:  local,
		})
	}
	return result, nil
}

// MapQBitPath rewrites a remote qBittorrent path to a local path using the
// longest-prefix matching PathMap after normalizing trailing slashes.
// If no mapping matches, remotePath is returned unchanged.
func (c *Config) MapQBitPath(remotePath string) string {
	if c == nil || len(c.QBittorrent.PathMaps) == 0 || remotePath == "" {
		return remotePath
	}

	normInput := normalizeSlashPath(remotePath)

	var (
		matched     bool
		bestLen     int
		bestLocal   string
		bestRemRest string
	)

	for _, pm := range c.QBittorrent.PathMaps {
		if pm.Remote == "" || pm.Local == "" {
			continue
		}
		normRemote := normalizeSlashPath(pm.Remote)
		normLocal := normalizeSlashPath(pm.Local)

		rest, ok := matchPathPrefix(normInput, normRemote)
		if !ok {
			continue
		}
		if !matched || len(normRemote) > bestLen {
			matched = true
			bestLen = len(normRemote)
			bestLocal = normLocal
			bestRemRest = rest
		}
	}

	if !matched {
		return remotePath
	}
	if bestRemRest == "" {
		return bestLocal
	}
	if bestLocal == "/" {
		return "/" + bestRemRest
	}
	return bestLocal + "/" + bestRemRest
}

func defaultConfig() *Config {
	return &Config{
		ListenAddr:     defaultListenAddr,
		DatabaseSchema: defaultDatabaseSchema,
		LibraryDir:     defaultLibraryDir,
		CoversDir:      defaultCoversDir,
		CacheDir:       defaultCacheDir,
		Auth: AuthConfig{
			SessionTTLHours: defaultSessionTTLHours,
		},
		Hardcover: HardcoverConfig{
			Endpoint: defaultHardcoverEndpoint,
		},
		QBittorrent: QBittorrentConfig{
			Category: defaultQBitCategory,
		},
	}
}

func envKeyToKoanfKey(key string) string {
	if strings.Contains(key, "__") {
		return strings.ReplaceAll(key, "__", ".")
	}
	for _, prefix := range sectionPrefixes {
		if strings.HasPrefix(key, prefix) {
			return strings.TrimSuffix(prefix, "_") + "." + strings.TrimPrefix(key, prefix)
		}
	}
	return key
}

func parseIntSlice(raw string) ([]int, error) {
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid integer %q: %w", p, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func normalizeSlashPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	cleaned := path.Clean(p)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func matchPathPrefix(target, prefix string) (string, bool) {
	if prefix == "" {
		return "", false
	}
	if prefix == "/" {
		if !strings.HasPrefix(target, "/") {
			return "", false
		}
		return strings.TrimPrefix(target, "/"), true
	}
	if target == prefix {
		return "", true
	}
	if strings.HasPrefix(target, prefix+"/") {
		return strings.TrimPrefix(target, prefix+"/"), true
	}
	return "", false
}
