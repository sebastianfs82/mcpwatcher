// Package config reads the runtime configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

// Config holds all runtime configuration.
type Config struct {
	// MetaMCPURL is the base URL of MetaMCP, e.g. http://metamcp:12008.
	MetaMCPURL string
	// MetaMCPEmail and MetaMCPPassword sign in to the admin API. The user must
	// have a password login and owns every server mcpwatcher creates.
	MetaMCPEmail    string
	MetaMCPPassword string

	// DockerEnabled turns the Docker label provider on.
	DockerEnabled bool
	// LabelPrefix is the prefix of all Docker labels, without the dot.
	LabelPrefix string
	// DefaultPort and DefaultPath build the URL of a labelled container that
	// sets no metamcp.url: http://<container>:<port><path>.
	DefaultPort int
	DefaultPath string

	// ConfigPath is a file or a directory of *.yml/*.yaml/*.json files with
	// server definitions. Empty disables the file provider.
	ConfigPath string
	// WatchConfig reloads the files as soon as they change.
	WatchConfig bool
	// PollInterval is how often the files are checked when inotify is not
	// available. 0 disables polling.
	PollInterval time.Duration

	// DefaultNamespaces are used by servers that name no namespaces.
	DefaultNamespaces []string
	// CreateNamespaces creates namespaces that do not exist yet.
	CreateNamespaces bool

	// AdoptExisting takes over a server with the same name that mcpwatcher did
	// not create (e.g. one created by Terraform or in the UI).
	AdoptExisting bool
	// DeleteOnStop deletes a container's server when the container stops. By
	// default it is set INACTIVE in its namespaces and reactivated on start.
	DeleteOnStop bool
	// DryRun logs every change without making it.
	DryRun bool

	ReconcileInterval time.Duration
	Debounce          time.Duration
	HealthAddr        string
	LogLevel          string
}

// Load reads and validates the configuration.
func Load() (*Config, error) {
	var errs []string
	fail := func(err error) {
		if err != nil {
			errs = append(errs, err.Error())
		}
	}

	password, err := getSecret("METAMCP_PASSWORD")
	fail(err)

	cfg := &Config{
		MetaMCPURL:        strings.TrimRight(getEnv("METAMCP_URL", ""), "/"),
		MetaMCPEmail:      getEnv("METAMCP_EMAIL", ""),
		MetaMCPPassword:   password,
		LabelPrefix:       strings.TrimSuffix(getEnv("LABEL_PREFIX", "metamcp"), "."),
		DefaultPath:       getEnv("DEFAULT_PATH", "/mcp"),
		ConfigPath:        getEnv("CONFIG_PATH", ""),
		DefaultNamespaces: spec.SplitList(getEnv("DEFAULT_NAMESPACES", "")),
		HealthAddr:        getEnv("HEALTH_ADDR", ":8080"),
		LogLevel:          getEnv("LOG_LEVEL", "info"),
	}

	cfg.DockerEnabled, err = getBool("DOCKER_ENABLED", true)
	fail(err)
	cfg.WatchConfig, err = getBool("WATCH_CONFIG", true)
	fail(err)
	cfg.CreateNamespaces, err = getBool("CREATE_NAMESPACES", true)
	fail(err)
	cfg.AdoptExisting, err = getBool("ADOPT_EXISTING", true)
	fail(err)
	cfg.DeleteOnStop, err = getBool("DELETE_ON_STOP", false)
	fail(err)
	cfg.DryRun, err = getBool("DRY_RUN", false)
	fail(err)
	cfg.DefaultPort, err = getInt("DEFAULT_PORT", 3000)
	fail(err)
	cfg.ReconcileInterval, err = getDuration("RECONCILE_INTERVAL", 5*time.Minute)
	fail(err)
	cfg.Debounce, err = getDuration("DEBOUNCE", 2*time.Second)
	fail(err)
	cfg.PollInterval, err = getDuration("WATCH_POLL_INTERVAL", 5*time.Second)
	fail(err)

	if cfg.MetaMCPURL == "" {
		errs = append(errs, "METAMCP_URL is required")
	}
	if cfg.MetaMCPEmail == "" {
		errs = append(errs, "METAMCP_EMAIL is required")
	}
	if cfg.MetaMCPPassword == "" {
		errs = append(errs, "METAMCP_PASSWORD or METAMCP_PASSWORD_FILE is required")
	}
	if !cfg.DockerEnabled && cfg.ConfigPath == "" {
		errs = append(errs, "nothing to watch: DOCKER_ENABLED is false and CONFIG_PATH is empty")
	}
	if cfg.LabelPrefix == "" {
		errs = append(errs, "LABEL_PREFIX must not be empty")
	}
	if !strings.HasPrefix(cfg.DefaultPath, "/") {
		errs = append(errs, "DEFAULT_PATH must start with /")
	}
	if cfg.Debounce < 0 {
		errs = append(errs, "DEBOUNCE must not be negative")
	}
	if cfg.PollInterval < 0 {
		errs = append(errs, "WATCH_POLL_INTERVAL must not be negative")
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

// getSecret reads KEY, or the file named by KEY_FILE (Docker secrets style).
func getSecret(key string) (string, error) {
	if path := os.Getenv(key + "_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", key, err)
		}
		return strings.TrimRight(string(data), "\r\n"), nil
	}
	return os.Getenv(key), nil
}

func getBool(key string, fallback bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback, fmt.Errorf("%s: invalid boolean %q", key, v)
	}
	return b, nil
}

func getInt(key string, fallback int) (int, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	i, err := strconv.Atoi(v)
	if err != nil || i < 1 || i > 65535 {
		return fallback, fmt.Errorf("%s: invalid port %q", key, v)
	}
	return i, nil
}

func getDuration(key string, fallback time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback, fmt.Errorf("%s: invalid duration %q", key, v)
	}
	return d, nil
}
