package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
)

// Matches config fields that must stay hidden from aliases
var secretFieldPattern = regexp.MustCompile(`(?i)(secret|token|password|api_?key)`)

func TestSecretConfigFieldsCarrySecretTag(t *testing.T) {
	assertSecretTags(t, reflect.TypeOf(Config{}), "Config")
}

func assertSecretTags(t *testing.T, typ reflect.Type, path string) {
	t.Helper()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		fieldPath := path + "." + field.Name
		ft := field.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			assertSecretTags(t, ft, fieldPath)
			continue
		}
		if secretFieldPattern.MatchString(field.Name) && field.Tag.Get("alias") != "secret" {
			if fieldPath == "Config.AI.MaxTokens" {
				continue
			}
			t.Errorf("field %s matches secret pattern without alias secret tag", fieldPath)
		}
	}
}
func TestAsyncCommands(t *testing.T) {
	for _, tt := range []struct {
		name, yaml, env string
		want            []string
	}{
		{"defaults", "{}", "", []string{"spark", "spark:spark"}},
		{"replace", "minecraft:\n  async_commands: [plugin report]", "", []string{"plugin report"}},
		{"disable", "minecraft:\n  async_commands: []", "", []string{}},
		{"env", "minecraft:\n  async_commands: [other]", "spark,plugin report", []string{"spark", "plugin report"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DISCOPANEL_MINECRAFT_ASYNC_COMMANDS", tt.env)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tt.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Minecraft.AsyncCommands; !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestMCPConfig(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MCP.Enabled || cfg.MCP.ReadOnly || len(cfg.MCP.AllowedOrigins) != 0 {
			t.Fatalf("unexpected defaults: %+v", cfg.MCP)
		}
	})

	t.Run("yaml and env", func(t *testing.T) {
		t.Setenv("DISCOPANEL_MCP_ENABLED", "true")
		t.Setenv("DISCOPANEL_MCP_READ_ONLY", "true")
		t.Setenv("DISCOPANEL_MCP_ALLOWED_ORIGINS", "https://app.example.com/,http://localhost:3000")
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		wantOrigins := []string{"https://app.example.com", "http://localhost:3000"}
		if !cfg.MCP.Enabled || !cfg.MCP.ReadOnly || !reflect.DeepEqual(cfg.MCP.AllowedOrigins, wantOrigins) {
			t.Fatalf("got %+v, want enabled=true read_only=true origins=%v", cfg.MCP, wantOrigins)
		}
	})

	t.Run("invalid origin rejected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("mcp:\n  allowed_origins: ['ftp://bad.example.com']\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatal("expected error for invalid mcp.allowed_origins")
		}
	})
}

func TestAIConfig(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.AI.Enabled || cfg.AI.Provider != "openai" || cfg.AI.BaseURL != "https://api.openai.com/v1" || cfg.AI.Model != "gpt-4o-mini" || cfg.AI.MaxSteps != 12 || cfg.AI.MaxTokens != 8192 || cfg.AI.ReadOnly || cfg.AI.AllowPrivateEndpoints {
			t.Fatalf("unexpected AI defaults: %+v", cfg.AI)
		}
	})

	t.Run("env overrides", func(t *testing.T) {
		t.Setenv("DISCOPANEL_AI_ENABLED", "true")
		t.Setenv("DISCOPANEL_AI_PROVIDER", "anthropic")
		t.Setenv("DISCOPANEL_AI_BASE_URL", "https://api.anthropic.com/")
		t.Setenv("DISCOPANEL_AI_API_KEY", "sk-ant-test")
		t.Setenv("DISCOPANEL_AI_MODEL", "claude-sonnet-4-20250514")
		t.Setenv("DISCOPANEL_AI_MAX_STEPS", "8")
		t.Setenv("DISCOPANEL_AI_MAX_TOKENS", "4096")
		t.Setenv("DISCOPANEL_AI_READ_ONLY", "true")
		t.Setenv("DISCOPANEL_AI_ALLOW_PRIVATE_ENDPOINTS", "true")
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.AI.Enabled || cfg.AI.Provider != "anthropic" || cfg.AI.BaseURL != "https://api.anthropic.com" || cfg.AI.APIKey != "sk-ant-test" || cfg.AI.Model != "claude-sonnet-4-20250514" || cfg.AI.MaxSteps != 8 || cfg.AI.MaxTokens != 4096 || !cfg.AI.ReadOnly || !cfg.AI.AllowPrivateEndpoints {
			t.Fatalf("unexpected AI env config: %+v", cfg.AI)
		}
	})

	t.Run("gemini and ollama providers accepted", func(t *testing.T) {
		for _, p := range []string{"gemini", "ollama"} {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("ai:\n  provider: "+p+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("expected provider %q to be valid, got %v", p, err)
			}
			if cfg.AI.Provider != p {
				t.Fatalf("got provider %q, want %q", cfg.AI.Provider, p)
			}
		}
	})

	t.Run("invalid provider rejected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("ai:\n  provider: unsupported\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatal("expected error for invalid ai.provider")
		}
	})
}
