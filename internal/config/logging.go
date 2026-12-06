package config

import (
	"log"
	"log/slog"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/logbook"
	"github.com/dimaskiddo/rllmx/internal/platform/logx"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// logDir and logFile name the dated files: storage/logs/rllmx-YYYY-MM-DD.log.
// The folder is relative to where the program runs, as the data folder is.
const (
	logDir  = "storage/logs"
	logFile = "rllmx"
)

// console is the ring the dashboard's Console Log reads. It is built here, so
// every line the logger writes also lands in it, whatever the sinks.
var console = logbook.New(logbook.Size)

// ConsoleLog returns the ring every clean log entry also lands in.
func ConsoleLog() *logbook.Book { return console }

var (
	logOnce sync.Once
	logErr  error
)

// initLogging builds the process logger from LOG_OUTPUT and LOG_LEVEL, in front
// of the console ring. It runs once, after the settings are checked; a file that
// cannot be opened stops the start with one line.
func initLogging(cfg *settings.Config) error {
	logOnce.Do(func() {
		output, err := settings.ParseLogOutput(cfg.Logging.Output)
		if err != nil {
			output = settings.LogOutput{File: true, Stdout: true}
		}
		level, err := redactor.ParseLevel(cfg.Logging.Level)
		if err != nil {
			level = redactor.LevelInfo
		}
		dir := ""
		if output.File {
			dir = logDir
		}
		out, err := redactor.NewOutput(redactor.Options{
			Dir: dir, File: logFile, Stdout: output.Stdout,
			Level: level, Env: cfg.App.Env,
			Tee: func(l string, at time.Time, message string) { console.Add(l, at, message) },
		})
		if err != nil {
			logErr = err
			return
		}
		logx.Set(out.Logger())
		// A module that logs through the standard library reaches the same
		// redacting sinks instead of stderr.
		slog.SetDefault(slog.New(out.Handler()))
		log.SetFlags(0)
		log.SetOutput(slog.NewLogLogger(out.Handler(), slog.LevelInfo).Writer())
	})
	return logErr
}
