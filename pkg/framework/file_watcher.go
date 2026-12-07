/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package framework

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/go-logr/logr"
)

// FileEventType enumerates the file event kinds a watcher can subscribe to.
type FileEventType int

// File event kinds a watcher can subscribe to.
const (
	// FileCreated fires when a watched file is created.
	FileCreated FileEventType = iota
	// FileModified fires when a watched file is written to.
	FileModified
	// FileDeleted fires when a watched file is removed or renamed.
	FileDeleted
)

// String returns the string representation of the event type.
func (t FileEventType) String() string {
	switch t {
	case FileCreated:
		return "Created"
	case FileModified:
		return "Modified"
	case FileDeleted:
		return "Deleted"
	default:
		return "Unknown"
	}
}

// FileEvent describes a single file system event.
type FileEvent struct {
	Path      string        // File path.
	EventType FileEventType // Event type.
	Timestamp time.Time     // Time the event occurred.
}

// FileWatcherCallback is invoked when a watched file event occurs.
type FileWatcherCallback func(event FileEvent)

// FileWatcherConfig configures one file watcher registration.
type FileWatcherConfig struct {
	// WatchPath is the file or directory path to watch. A directory watch
	// delivers events for files directly inside the directory; a file watch
	// delivers events for the watched file itself.
	WatchPath string
	// FileNames restricts events to these file names (matched by base name).
	FileNames []string
	// FilePattern is an optional regular expression matched against file
	// names; empty means all files. Examples: ".*\\.txt$", "^config\\.",
	// "kubelet\\.sock$".
	FilePattern string
	// filePatternRegex is the compiled FilePattern (internal use).
	filePatternRegex *regexp.Regexp
	// EventTypes lists the event types to handle; empty means all types.
	EventTypes []FileEventType
	// Callback handles matching events.
	Callback FileWatcherCallback
	// PluginName is the name of the plugin that registered this watcher.
	PluginName string
}

// FileWatcherManager watches registered paths and dispatches file events to
// the matching watcher callbacks.
type FileWatcherManager struct {
	watchers  []*FileWatcherConfig
	watcher   *fsnotify.Watcher
	eventChan chan FileEvent
	stopChan  chan struct{}
	lock      sync.RWMutex
	logger    logr.Logger
	running   bool
}

// NewFileWatcherManager creates a file watcher manager.
func NewFileWatcherManager(logger logr.Logger) *FileWatcherManager {
	return &FileWatcherManager{
		watchers:  make([]*FileWatcherConfig, 0),
		eventChan: make(chan FileEvent, 100),
		stopChan:  make(chan struct{}),
		logger:    logger.WithValues("component", "file-watcher"),
		running:   false,
	}
}

// Register registers a file watcher configuration.
func (fwm *FileWatcherManager) Register(config *FileWatcherConfig) error {
	fwm.lock.Lock()
	defer fwm.lock.Unlock()

	if config == nil {
		return fmt.Errorf("file watcher config is nil")
	}

	if config.WatchPath == "" {
		return fmt.Errorf("watch path is empty")
	}

	config.WatchPath = strings.TrimSuffix(config.WatchPath, "/")

	if config.Callback == nil {
		return fmt.Errorf("callback is nil")
	}

	// Compile the file name pattern.
	if config.FilePattern != "" {
		regex, err := regexp.Compile(config.FilePattern)
		if err != nil {
			return fmt.Errorf("invalid file pattern regex %q: %w", config.FilePattern, err)
		}
		config.filePatternRegex = regex
	}

	fwm.watchers = append(fwm.watchers, config)
	fwm.logger.V(3).Info("file watcher registered",
		"plugin", config.PluginName,
		"path", config.WatchPath,
		"pattern", config.FilePattern)

	// When the manager is already running, add the watch immediately so a
	// late registration receives events too (Start only adds the paths
	// registered before it). Like Start, this is best-effort: the path may
	// not exist yet, and a later Stop->Start picks the registration up.
	if fwm.running && fwm.watcher != nil {
		if err := fwm.watcher.Add(config.WatchPath); err != nil {
			fwm.logger.Error(err, "failed to add watch path",
				"path", config.WatchPath,
				"plugin", config.PluginName)
		}
	}

	return nil
}

// Start starts watching all registered paths.
func (fwm *FileWatcherManager) Start() error {
	fwm.lock.Lock()
	defer fwm.lock.Unlock()

	if fwm.running {
		return fmt.Errorf("file watcher manager already running")
	}

	// Create the fsnotify watcher.
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create fsnotify watcher: %w", err)
	}
	fwm.watcher = watcher

	// A fresh stop channel per run: Stop closes it, so a Stop->Start
	// restart must not reuse the closed channel (the new loops would exit
	// immediately and a second Stop would panic on double close).
	fwm.stopChan = make(chan struct{})

	// Add every path that needs watching.
	watchedPaths := make(map[string]bool)
	for _, config := range fwm.watchers {
		// Avoid adding the same path twice.
		if watchedPaths[config.WatchPath] {
			continue
		}

		err := fwm.watcher.Add(config.WatchPath)
		if err != nil {
			fwm.logger.Error(err, "failed to add watch path",
				"path", config.WatchPath,
				"plugin", config.PluginName)
			continue
		}

		watchedPaths[config.WatchPath] = true
		fwm.logger.V(3).Info("watching path", "path", config.WatchPath)
	}

	fwm.running = true

	// Launch the event processing goroutines with local references to the
	// watcher and stop channel: Stop/Start replace the fwm fields under the
	// lock, so the goroutines must never read them.
	go fwm.watchLoop(watcher, fwm.stopChan)
	go fwm.handleEvents(fwm.stopChan)

	fwm.logger.Info("file watcher manager started", "watchers", len(fwm.watchers))
	return nil
}

// Stop stops the file watcher manager.
func (fwm *FileWatcherManager) Stop() {
	fwm.lock.Lock()
	defer fwm.lock.Unlock()

	if !fwm.running {
		return
	}

	close(fwm.stopChan)

	if fwm.watcher != nil {
		if err := fwm.watcher.Close(); err != nil {
			fwm.logger.Error(err, "failed to close fsnotify watcher")
		}
		// Keep fwm.watcher set: the running loops hold their own local
		// references and exit via the closed stop channel / closed Events
		// channel; Start replaces the field under the lock.
	}

	fwm.running = false
	fwm.logger.Info("file watcher manager stopped")
}

// GetEventChannel returns the channel of file events.
func (fwm *FileWatcherManager) GetEventChannel() <-chan FileEvent {
	return fwm.eventChan
}

// watchLoop is the fsnotify event loop. watcher and stopChan are the local
// references captured at Start; the fwm fields may be replaced by a
// concurrent Stop/Start and must not be read here.
func (fwm *FileWatcherManager) watchLoop(watcher *fsnotify.Watcher, stopChan <-chan struct{}) {
	for {
		select {
		case <-stopChan:
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			fwm.processEvent(event, stopChan)
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			fwm.logger.Error(err, "file watcher error")
		}
	}
}

// processEvent converts an fsnotify event into a FileEvent.
func (fwm *FileWatcherManager) processEvent(event fsnotify.Event, stopChan <-chan struct{}) {
	var fileEvent FileEvent
	fileEvent.Path = event.Name
	fileEvent.Timestamp = time.Now()

	// Map the fsnotify operation to our event type.
	switch {
	case event.Op&fsnotify.Create == fsnotify.Create:
		fileEvent.EventType = FileCreated
	case event.Op&fsnotify.Write == fsnotify.Write:
		fileEvent.EventType = FileModified
	case event.Op&fsnotify.Remove == fsnotify.Remove, event.Op&fsnotify.Rename == fsnotify.Rename:
		fileEvent.EventType = FileDeleted
	default:
		// Ignore other event types.
		return
	}

	fwm.logger.V(4).Info("fsnotify event",
		"path", event.Name,
		"op", event.Op.String(),
		"type", fileEvent.EventType.String())

	// Publish the event to the channel.
	select {
	case fwm.eventChan <- fileEvent:
	case <-stopChan:
		return
	default:
		fwm.logger.V(2).Info("event channel full, dropping event", "path", event.Name)
	}
}

// handleEvents consumes events and dispatches them to watchers.
func (fwm *FileWatcherManager) handleEvents(stopChan <-chan struct{}) {
	for {
		select {
		case <-stopChan:
			return
		case event := <-fwm.eventChan:
			fwm.dispatchEvent(event)
		}
	}
}

// dispatchEvent delivers an event to every matching watcher.
func (fwm *FileWatcherManager) dispatchEvent(event FileEvent) {
	fwm.lock.RLock()
	watchers := make([]*FileWatcherConfig, len(fwm.watchers))
	copy(watchers, fwm.watchers)
	fwm.lock.RUnlock()

	fwm.logger.V(6).Info("dispatching file event",
		"path", event.Path,
		"type", event.EventType.String(),
		"time", event.Timestamp)

	for _, watcher := range watchers {
		// Match a directory watch (event on a file directly inside the
		// watched directory) or a direct file watch (event on the watched
		// file itself).
		if watcher.WatchPath != filepath.Dir(event.Path) && watcher.WatchPath != event.Path {
			continue
		}

		if len(watcher.FileNames) != 0 {
			matched := false
			for _, fileName := range watcher.FileNames {
				if filepath.Base(fileName) == filepath.Base(event.Path) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		} else if watcher.filePatternRegex != nil {
			fileName := filepath.Base(event.Path)
			if !watcher.filePatternRegex.MatchString(fileName) {
				fwm.logger.V(6).Info("file name does not match regex pattern",
					"path", event.Path,
					"fileName", fileName,
					"pattern", watcher.FilePattern)
				continue
			}
		}
		// Check whether the event type matches.
		if !fwm.shouldHandleEvent(watcher, event.EventType) {
			continue
		}

		// Invoke the callback asynchronously.
		go fwm.safeCallback(watcher, event)
	}
}

// shouldHandleEvent reports whether the watcher handles this event type.
func (fwm *FileWatcherManager) shouldHandleEvent(watcher *FileWatcherConfig, eventType FileEventType) bool {
	if len(watcher.EventTypes) == 0 {
		return true // No event types specified: handle all events.
	}
	for _, et := range watcher.EventTypes {
		if et == eventType {
			return true
		}
	}
	return false
}

// safeCallback invokes the callback and recovers from panics.
func (fwm *FileWatcherManager) safeCallback(watcher *FileWatcherConfig, event FileEvent) {
	defer func() {
		if r := recover(); r != nil {
			fwm.logger.Error(fmt.Errorf("panic in file event handler: %v", r),
				"file watcher callback panic",
				"plugin", watcher.PluginName,
				"path", event.Path)
		}
	}()

	watcher.Callback(event)
}
