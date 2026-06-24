package salopulse

import (
	"log"
	"os"
)

// Logger is the minimal logging interface used by the SDK. The host app may
// supply its own implementation via Config.Logger; otherwise a stderr-backed
// default that only emits warnings/errors is used (mirroring the Ruby SDK's
// Logger::WARN default level).
type Logger interface {
	Warn(msg string)
	Error(msg string)
}

type stdLogger struct {
	l *log.Logger
}

func defaultLogger() Logger {
	return &stdLogger{l: log.New(os.Stderr, "", log.LstdFlags)}
}

func (s *stdLogger) Warn(msg string)  { s.l.Println("WARN " + msg) }
func (s *stdLogger) Error(msg string) { s.l.Println("ERROR " + msg) }
