package salopulse

import (
	"log"
	"os"
)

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
