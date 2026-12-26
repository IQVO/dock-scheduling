package main

import (
	"log/slog"
	"os"
	"strings"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/telemetry"
)

// newLogger builds the JSON logger on stdout; LOG_LEVEL debug|info|warn|warning|error
// (case-insensitive, default info).
func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(telemetry.WithTraceContext(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})))
}
