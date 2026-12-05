package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeConfigFile 落一份配置文件，返回路径。
func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return path
}

// TestLoadConfig_Precedence 覆盖三层优先级：配置文件 < env < 显式 flag。
//
// 这是本次配置管线的核心契约——三层各自都能改值，且压过下一层。
func TestLoadConfig_Precedence(t *testing.T) {
	path := writeConfigFile(t, ""+
		"router: https://10.0.0.1\n"+
		"token: file-token\n"+
		"listen: :9111\n")

	t.Run("file only", func(t *testing.T) {
		cfg, err := loadConfig([]string{"-config", path}, os.Stderr)
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.Router != "https://10.0.0.1" {
			t.Errorf("router = %q, want https://10.0.0.1", cfg.Router)
		}
		if cfg.Token != "file-token" {
			t.Errorf("token = %q, want file-token", cfg.Token)
		}
		if cfg.Listen != ":9111" {
			t.Errorf("listen = %q, want :9111", cfg.Listen)
		}
		// 文件没写的字段回落到 default tag。
		if cfg.Namespace != "ikuai" {
			t.Errorf("namespace = %q, want ikuai", cfg.Namespace)
		}
		if cfg.BreakerFailures != 3 {
			t.Errorf("breaker failures = %d, want 3", cfg.BreakerFailures)
		}
		if cfg.BreakerCooldown != 30*time.Second {
			t.Errorf("breaker cooldown = %s, want 30s", cfg.BreakerCooldown)
		}
	})

	t.Run("env beats file", func(t *testing.T) {
		t.Setenv("IKUAI_TOKEN", "env-token")
		t.Setenv("IKUAI_LISTEN", ":9222")
		cfg, err := loadConfig([]string{"-config", path}, os.Stderr)
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.Token != "env-token" {
			t.Errorf("token = %q, want env-token", cfg.Token)
		}
		if cfg.Listen != ":9222" {
			t.Errorf("listen = %q, want :9222", cfg.Listen)
		}
	})

	t.Run("flag beats env", func(t *testing.T) {
		t.Setenv("IKUAI_TOKEN", "env-token")
		cfg, err := loadConfig([]string{"-config", path, "-token", "flag-token"}, os.Stderr)
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.Token != "flag-token" {
			t.Errorf("token = %q, want flag-token", cfg.Token)
		}
	})
}

// TestLoadConfig_NoConfigFile 不用 -config 时，缺省全部来自 default tag。
func TestLoadConfig_NoConfigFile(t *testing.T) {
	cfg, err := loadConfig([]string{"-token", "t"}, os.Stderr)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Router != "https://192.168.1.1" {
		t.Errorf("router = %q, want https://192.168.1.1", cfg.Router)
	}
	if cfg.Listen != ":9100" {
		t.Errorf("listen = %q, want :9100", cfg.Listen)
	}
	if cfg.MetricsPath != "/metrics" {
		t.Errorf("metrics path = %q, want /metrics", cfg.MetricsPath)
	}
	if cfg.ShutdownTimeout != 15*time.Second {
		t.Errorf("shutdown timeout = %s, want 15s", cfg.ShutdownTimeout)
	}
	if !cfg.Insecure {
		t.Error("insecure = false, want true (default)")
	}
}

// TestLoadConfig_MissingRequired 必填项缺失时一次性列全问题。
func TestLoadConfig_MissingRequired(t *testing.T) {
	_, err := loadConfig([]string{}, os.Stderr)
	if err == nil {
		t.Fatal("want error for missing token")
	}
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("want *ConfigError, got %T", err)
	}
	if len(ce.Problems) == 0 {
		t.Fatal("want aggregated problems")
	}
	joined := strings.Join(ce.Problems, "|")
	if !strings.Contains(joined, "token") {
		t.Errorf("problems = %v, want token mentioned", ce.Problems)
	}
}

// TestLoadConfig_DeprecatedCredentials 保留旧语义：username/password 只在
// token 缺失时才是问题（v4-only SDK 一直以来的行为）。
func TestLoadConfig_DeprecatedCredentials(t *testing.T) {
	_, err := loadConfig([]string{"-username", "admin", "-password", "x"}, os.Stderr)
	if err == nil {
		t.Fatal("want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "token") || !strings.Contains(msg, "username/password") {
		t.Errorf("error = %v, want token + username/password mentioned", msg)
	}

	if _, err := loadConfig([]string{"-token", "t", "-username", "admin"}, os.Stderr); err != nil {
		t.Fatalf("token present must not trigger deprecated complaint: %v", err)
	}
}

// TestLoadConfig_RangeValidatedAfterOverrides 区间校验必须发生在 env / flag
// 覆写之后。
//
// core/config 的 LoadFile 内建 tag 接线会在解码文件后立刻 ValidateTags——
// 那一刻 env 与显式 flag 还没参与覆写，于是「基线配置文件 + env/flag 覆盖」
// 这条 12-factor 主线会被文件里的旧值当场毙掉（文件写 breaker_failures: 0、
// env 给 5 ⇒ 仍然 exit 2），且报错指向文件、把运维引到错误的方向。
func TestLoadConfig_RangeValidatedAfterOverrides(t *testing.T) {
	path := writeConfigFile(t, "router: https://10.0.0.1\n"+
		"token: file-token\n"+
		"breaker_failures: 0\n"+
		"breaker_cooldown: 0s\n")

	t.Run("env overrides an out-of-range file value", func(t *testing.T) {
		t.Setenv("IKUAI_BREAKER_FAILURES", "5")
		t.Setenv("IKUAI_BREAKER_COOLDOWN", "30s")
		cfg, err := loadConfig([]string{"-config", path}, os.Stderr)
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.BreakerFailures != 5 {
			t.Errorf("breaker failures = %d, want 5", cfg.BreakerFailures)
		}
		if cfg.BreakerCooldown != 30*time.Second {
			t.Errorf("breaker cooldown = %s, want 30s", cfg.BreakerCooldown)
		}
	})

	t.Run("flag overrides an out-of-range file value", func(t *testing.T) {
		cfg, err := loadConfig([]string{"-config", path, "-breaker-failures", "5", "-breaker-cooldown", "30s"}, os.Stderr)
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.BreakerFailures != 5 {
			t.Errorf("breaker failures = %d, want 5", cfg.BreakerFailures)
		}
		if cfg.BreakerCooldown != 30*time.Second {
			t.Errorf("breaker cooldown = %s, want 30s", cfg.BreakerCooldown)
		}
	})

	t.Run("without an override the file value is still rejected", func(t *testing.T) {
		_, err := loadConfig([]string{"-config", path}, os.Stderr)
		if err == nil {
			t.Fatal("want error for the out-of-range file value")
		}
		var ce *ConfigError
		if !errors.As(err, &ce) {
			t.Fatalf("want *ConfigError, got %T", err)
		}
		joined := strings.Join(ce.Problems, "|")
		if !strings.Contains(joined, "breaker_failures") || !strings.Contains(joined, "breaker_cooldown") {
			t.Errorf("problems = %v, want both breaker ranges mentioned", ce.Problems)
		}
	})
}

// TestLoadConfig_UnknownKeyRejected 配置文件里的未知键直接拒载——拼错的键
// 静默忽略会让配置「看着生效、其实没生效」。
func TestLoadConfig_UnknownKeyRejected(t *testing.T) {
	path := writeConfigFile(t, ""+
		"token: t\n"+
		"router: https://10.0.0.1\n"+
		"listen_addres: :9100\n")

	_, err := loadConfig([]string{"-config", path}, os.Stderr)
	if err == nil {
		t.Fatal("want error for unknown key")
	}
	if !strings.Contains(err.Error(), "listen_addres") {
		t.Errorf("error = %v, want unknown key named", err)
	}
}

// TestLoadConfig_RangeViolation 超出 range 的值 fail-closed。
func TestLoadConfig_RangeViolation(t *testing.T) {
	_, err := loadConfig([]string{"-token", "t", "-breaker-failures", "0"}, os.Stderr)
	if err == nil {
		t.Fatal("want error for out-of-range breaker failures")
	}
}

// TestLoadConfig_RejectsInvalidListenAndPath pins the configuration values
// that break the process in ways an operator cannot see.
//
//   - an empty listen address makes net.Listen fall back to a random port,
//     so the exporter keeps running while Prometheus scrapes nothing;
//   - an empty metrics path makes the mux register an invalid pattern,
//     which panics at startup;
//   - a metrics path without a leading slash is not a valid route at all;
//   - an empty namespace turns every metric name into a bare "_name".
//
// They are configuration problems, so they belong in the aggregated
// configuration error — not in a panic or a silently wrong scrape surface.
func TestLoadConfig_RejectsInvalidListenAndPath(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"empty listen", []string{"-token", "t", "-listen", ""}, "listen"},
		{"empty metrics path", []string{"-token", "t", "-path", ""}, "metrics_path"},
		{"metrics path without leading slash", []string{"-token", "t", "-path", "metrics"}, "metrics_path"},
		{"empty namespace", []string{"-token", "t", "-namespace", ""}, "namespace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(tc.args, os.Stderr)
			if err == nil {
				t.Fatalf("want an error for %s", tc.name)
			}
			var ce *ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("want *ConfigError, got %T", err)
			}
			joined := strings.Join(ce.Problems, "|")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("problems = %v, want %q mentioned", ce.Problems, tc.want)
			}
		})
	}
}

// TestLoadConfig_NamespaceMustBeAMetricPrefix pins the namespace rules.
//
// A namespace that is not a legal metric-name prefix does not fail loudly:
// the exposition encoder rewrites the offending character as an underscore,
// so "-namespace ikuai-exporter" silently exposes ikuai_exporter_up — a
// different name than the one configured, and a different name than the
// shipped alert rules match on (they would never fire).
func TestLoadConfig_NamespaceMustBeAMetricPrefix(t *testing.T) {
	invalid := []string{
		"ikuai-exporter", // a dash is not a legal metric-name character
		"ikuai exporter", // a space
		"ikuai.exporter", // a dot
		"2ikuai",         // a leading digit
	}
	for _, ns := range invalid {
		_, err := loadConfig([]string{"-token", "t", "-namespace", ns}, os.Stderr)
		if err == nil {
			t.Errorf("namespace %q was accepted; want a configuration error", ns)
			continue
		}
		var ce *ConfigError
		if !errors.As(err, &ce) {
			t.Fatalf("want *ConfigError, got %T", err)
		}
		if !strings.Contains(strings.Join(ce.Problems, "|"), "namespace") {
			t.Errorf("problems = %v, want namespace mentioned", ce.Problems)
		}
	}

	for _, ns := range []string{"ikuai", "ikuai_home", "IKUAI2", "a"} {
		cfg, err := loadConfig([]string{"-token", "t", "-namespace", ns}, os.Stderr)
		if err != nil {
			t.Errorf("namespace %q was rejected: %v", ns, err)
			continue
		}
		if cfg.Namespace != ns {
			t.Errorf("namespace = %q, want %q", cfg.Namespace, ns)
		}
	}
}

// TestLoadConfig_CollectTimeout pins the collection budget.
//
// The default has to stay below Prometheus's default scrape_timeout (10s):
// a router that stops answering must be reported as ikuai_up=0, not as a
// scrape that timed out on the client side (which reads as "the exporter is
// down" and points the operator at the wrong machine).
func TestLoadConfig_CollectTimeout(t *testing.T) {
	cfg, err := loadConfig([]string{"-token", "t"}, os.Stderr)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.CollectTimeout != 9*time.Second {
		t.Errorf("collect timeout = %s, want 9s (below Prometheus's default 10s scrape_timeout)", cfg.CollectTimeout)
	}

	cfg, err = loadConfig([]string{"-token", "t", "-collect-timeout", "20s"}, os.Stderr)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.CollectTimeout != 20*time.Second {
		t.Errorf("collect timeout = %s, want 20s", cfg.CollectTimeout)
	}

	for _, bad := range []string{"0s", "-1s", "10m"} {
		if _, err := loadConfig([]string{"-token", "t", "-collect-timeout", bad}, os.Stderr); err == nil {
			t.Errorf("collect timeout %q was accepted; want a configuration error", bad)
		}
	}
}
