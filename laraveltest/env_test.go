package laraveltest_test

import (
	"os"
	"path/filepath"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/laraveltest"
)

func TestNewReadsDotenvAndPrefersEnvTestingWithEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := crypt.GenerateKey(crypt.AES256CBC)
	dotenv := "APP_NAME=Acme\nAPP_ENV=local\nAPP_KEY=" + key + "\nBCRYPT_ROUNDS=12\nSESSION_DRIVER=cookie\nALERTS_URL=https://hooks.example.com/dotenv\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotenv), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	// Without overrides, .env values take effect while APP_ENV is set to testing,
	// except that the testing defaults replace .env's BCRYPT_ROUNDS and
	// SESSION_DRIVER.
	base := laraveltest.New(t, alerting())
	cfg := config.From(base.Context())
	if cfg.App.Name != "Acme" {
		t.Errorf("App.Name = %q, want Acme", cfg.App.Name)
	}
	if cfg.App.Env != config.Testing {
		t.Errorf("App.Env = %q, want testing", cfg.App.Env)
	}
	if cfg.App.Key != key {
		t.Errorf("App.Key = %q, want %q", cfg.App.Key, key)
	}
	if cfg.Hashing.Rounds != 4 {
		t.Errorf("Hashing.Rounds = %d, want the testing default 4 instead of .env's 12", cfg.Hashing.Rounds)
	}
	if cfg.Session.Driver != "memory" {
		t.Errorf("Session.Driver = %q, want the testing default memory instead of .env's cookie", cfg.Session.Driver)
	}
	if got := servicesFrom(base.Context()).Alerts.URL; got != "https://hooks.example.com/dotenv" {
		t.Errorf("Alerts.URL = %q, want https://hooks.example.com/dotenv", got)
	}

	// The process environment replaces the testing defaults.
	t.Run("process environment", func(t *testing.T) {
		t.Setenv("BCRYPT_ROUNDS", "6")
		exported := laraveltest.New(t, alerting())
		if got := config.From(exported.Context()).Hashing.Rounds; got != 6 {
			t.Errorf("Hashing.Rounds = %d, want 6 from the process environment", got)
		}
	})

	// Multiple laraveltest.Env options layer in order on top of .env for both
	// framework configuration and application services.
	layered := laraveltest.New(
		t,
		alerting(),
		laraveltest.Env(map[string]string{
			"BCRYPT_ROUNDS":  "10",
			"SESSION_DRIVER": "cookie",
			"APP_DEBUG":      "true",
			"ALERTS_TRIES":   "3",
		}),
		laraveltest.Env(map[string]string{
			"APP_DEBUG": "false",
		}),
	)
	cfg = config.From(layered.Context())
	if cfg.Hashing.Rounds != 10 {
		t.Errorf("Hashing.Rounds = %d, want 10", cfg.Hashing.Rounds)
	}
	if cfg.Session.Driver != "cookie" {
		t.Errorf("Session.Driver = %q, want cookie", cfg.Session.Driver)
	}
	if cfg.App.Debug {
		t.Error("App.Debug = true, want false from the later Env option")
	}
	if got := servicesFrom(layered.Context()).Alerts; got.URL != "https://hooks.example.com/dotenv" || got.Tries != 3 {
		t.Errorf("Alerts = %+v, want URL from .env and Tries 3 from the earlier Env option", got)
	}

	// When .env.testing exists, it replaces .env and the testing defaults, and
	// blank APP_KEY= falls back to a fresh generated key.
	envTesting := "APP_NAME=Acme Testing\nAPP_KEY=\nCACHE_STORE=discard\nALERTS_URL=https://hooks.example.com/testing\n"
	if err := os.WriteFile(filepath.Join(dir, ".env.testing"), []byte(envTesting), 0o600); err != nil {
		t.Fatal(err)
	}
	fromTesting := laraveltest.New(t, alerting())
	cfg = config.From(fromTesting.Context())
	if cfg.App.Name != "Acme Testing" {
		t.Errorf("App.Name = %q, want Acme Testing", cfg.App.Name)
	}
	if cfg.App.Key == "" || cfg.App.Key == key {
		t.Errorf("App.Key = %q, want a fresh key distinct from .env's", cfg.App.Key)
	}
	if cfg.Hashing.Rounds != 4 {
		t.Errorf("Hashing.Rounds = %d, want the testing default 4", cfg.Hashing.Rounds)
	}
	if cfg.Cache.Store != "discard" {
		t.Errorf("Cache.Store = %q, want discard from .env.testing", cfg.Cache.Store)
	}
	if got := servicesFrom(fromTesting.Context()).Alerts.URL; got != "https://hooks.example.com/testing" {
		t.Errorf("Alerts.URL = %q, want https://hooks.example.com/testing", got)
	}
}

func TestNewRefreshDatabaseDerivesTestCopyFromDotenvDatabaseURL(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=sqlite:storage/app/dev.sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	options := flights("")
	options.Config = nil
	client := laraveltest.New(t, options, laraveltest.RefreshDatabase)

	if got := config.From(client.Context()).Database.URL; got != "sqlite::memory:" {
		t.Errorf("Database.URL = %q, want sqlite::memory: instead of the .env file path", got)
	}
}
