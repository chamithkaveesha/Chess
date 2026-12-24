package config

import (
	"log/slog"
	"testing"
)

func TestLoad(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Config
		wantErr bool
	}{
		{
			name: "defaults",
			env:  map[string]string{"INSTANCE_ID": "test"},
			want: Config{
				HTTPAddr:    ":8080",
				DatabaseURL: "postgres://chess:chess@localhost:5432/chess?sslmode=disable",
				RedisURL:    "redis://localhost:6379/0",
				LogLevel:    slog.LevelInfo,
				InstanceID:  "test",
				EnginePath:  "stockfish",
			},
		},
		{
			name: "overrides",
			env: map[string]string{
				"HTTP_ADDR":    ":9000",
				"DATABASE_URL": "postgres://u:p@db:5432/x",
				"REDIS_URL":    "redis://cache:6379/1",
				"LOG_LEVEL":    "DEBUG",
				"AUTH_SECRET":  "secret",
				"INSTANCE_ID":  "server-2",
				"ENGINE_PATH":  "/opt/engine",
			},
			want: Config{
				HTTPAddr:    ":9000",
				DatabaseURL: "postgres://u:p@db:5432/x",
				RedisURL:    "redis://cache:6379/1",
				LogLevel:    slog.LevelDebug,
				AuthSecret:  "secret",
				InstanceID:  "server-2",
				EnginePath:  "/opt/engine",
			},
		},
		{
			name:    "bad log level",
			env:     map[string]string{"LOG_LEVEL": "loud", "INSTANCE_ID": "test"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := load(func(k string) string { return tt.env[k] })
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLoadDefaultsInstanceIDToHostname(t *testing.T) {
	got, err := load(func(string) string { return "" })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.InstanceID == "" {
		t.Error("InstanceID is empty; expected the hostname")
	}
}
