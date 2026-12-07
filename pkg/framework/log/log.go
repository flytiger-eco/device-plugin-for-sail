/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package log provides the process-wide logger built on klog's textlogger,
// with optional file output and runtime-adjustable verbosity.
package log

import (
	"flag"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/go-logr/logr"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/textlogger"
)

var logOnce sync.Once

var _logFile *os.File

// Logger holds the shared logger together with its verbosity configuration
// and flag set.
type Logger struct {
	defaultLogLevel *string
	fs              *flag.FlagSet
	config          *textlogger.Config
	logger          *logr.Logger
}

// Close closes the log file, if one was opened.
func Close() {
	if _logFile != nil {
		// Best-effort close during shutdown; a close error is not actionable.
		_ = _logFile.Close()
	}
}

func init() {
	GetLogger()
}

var _logger *Logger

// initLogFile opens the log file named by DEBUG_LOG_FILE, if set.
func initLogFile() error {
	file := os.Getenv("DEBUG_LOG_FILE")
	if file != "" {
		if err := os.MkdirAll(path.Dir(file), 0755); err != nil {
			return fmt.Errorf("failed to create directory %v: %w", path.Dir(file), err)
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			return fmt.Errorf("failed to open log file: %w", err)
		}
		_logFile = f
	}
	return nil
}

// GetLogger returns the process-wide logger, initializing it on first use.
// DEBUG_LOG_FILE redirects output to a file; DEBUG_LOG_LEVEL sets the
// initial verbosity.
func GetLogger() *logr.Logger {
	options := []textlogger.ConfigOption{}
	logOnce.Do(func() {
		if err := initLogFile(); err != nil {
			fmt.Println(err)
		}
		if _logFile != nil {
			options = append(options, textlogger.Output(_logFile))
		}
		fs := flag.NewFlagSet("logger", flag.PanicOnError)
		config := textlogger.NewConfig(options...)
		config.AddFlags(fs)
		if os.Getenv("DEBUG_LOG_LEVEL") != "" {
			if err := config.Verbosity().Set(os.Getenv("DEBUG_LOG_LEVEL")); err != nil {
				fmt.Println("failed to apply DEBUG_LOG_LEVEL:", err)
			}
		}
		logger := textlogger.NewLogger(config)
		klog.SetLogger(logger)
		_logger = &Logger{
			fs:     fs,
			config: config,
			logger: &logger,
		}
	})
	return _logger.logger
}

// SetLogLevel updates the logger verbosity at runtime.
func SetLogLevel(level string) {
	level = strings.Trim(strings.Trim(level, "\n"), " ")
	oldLevel := _logger.config.Verbosity().String()
	if _logger.defaultLogLevel == nil && oldLevel != "" {
		_logger.defaultLogLevel = &oldLevel
	}
	if err := _logger.config.Verbosity().Set(level); err != nil {
		_logger.logger.Error(err, "set log level failed")
	} else {
		_logger.logger.V(3).Info("update current log level", "old", oldLevel, "new", level)
	}
}

// GetLogLevel returns the current verbosity level.
func GetLogLevel() string {
	return _logger.config.Verbosity().String()
}

// ResetLogLevel restores the verbosity captured before the first
// SetLogLevel call.
func ResetLogLevel() {
	if _logger.defaultLogLevel != nil {
		if err := _logger.config.Verbosity().Set(*_logger.defaultLogLevel); err != nil {
			_logger.logger.Error(err, "reset log level failed")
		} else {
			_logger.logger.Info("reset log level", "default", *_logger.defaultLogLevel)
		}
	}
}

// GetFlagSet returns the logger's flag set.
func GetFlagSet() *flag.FlagSet {
	return _logger.fs
}
