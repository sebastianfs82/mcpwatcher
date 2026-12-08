package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func base(t *testing.T) {
	t.Setenv("METAMCP_PASSWORD_FILE", "")
	t.Setenv("METAMCP_URL", "http://metamcp:12008/")
	t.Setenv("METAMCP_EMAIL", "a@b.c")
	t.Setenv("METAMCP_PASSWORD", "pw")
}

func TestDefaults(t *testing.T) {
	base(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MetaMCPURL != "http://metamcp:12008" || !cfg.DockerEnabled || cfg.LabelPrefix != "metamcp" ||
		cfg.DefaultPort != 3000 || cfg.DefaultPath != "/mcp" || !cfg.AdoptExisting || cfg.DeleteOnStop ||
		!cfg.CreateNamespaces || cfg.ReconcileInterval != 5*time.Minute || len(cfg.DefaultNamespaces) != 0 {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestOverrides(t *testing.T) {
	base(t)
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	_ = os.WriteFile(pw, []byte("from-file\n"), 0o600)
	t.Setenv("METAMCP_PASSWORD_FILE", pw)
	t.Setenv("DEFAULT_NAMESPACES", "home, lab")
	t.Setenv("LABEL_PREFIX", "mcp.")
	t.Setenv("DOCKER_ENABLED", "false")
	t.Setenv("CONFIG_PATH", dir)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MetaMCPPassword != "from-file" || !slices.Equal(cfg.DefaultNamespaces, []string{"home", "lab"}) || cfg.LabelPrefix != "mcp" {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestErrors(t *testing.T) {
	t.Setenv("METAMCP_URL", "")
	t.Setenv("METAMCP_EMAIL", "")
	t.Setenv("METAMCP_PASSWORD", "")
	t.Setenv("METAMCP_PASSWORD_FILE", "")
	t.Setenv("DELETE_ON_STOP", "maybe")
	t.Setenv("DOCKER_ENABLED", "false")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"METAMCP_URL", "METAMCP_EMAIL", "METAMCP_PASSWORD", "DELETE_ON_STOP", "nothing to watch"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}
