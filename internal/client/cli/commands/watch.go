package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/fatih/color"
	"github.com/fsnotify/fsnotify"
	"github.com/mtiluk/potok/internal/client/vault"
	"github.com/spf13/cobra"
)

// watchOptions control how often watch syncs.
type watchOptions struct {
	// Interval is how often to check the server for other devices' changes.
	Interval time.Duration
	// Debounce is how long the folder must be quiet after a change before it
	// is pushed, so a burst of saves becomes one push.
	Debounce time.Duration
	// MaxDelay caps how long a stream of changes can postpone a push.
	MaxDelay time.Duration
	// MaxBackoff caps the wait between retries after errors.
	MaxBackoff time.Duration
}

func NewWatchCmd() *cobra.Command {
	opts := watchOptions{MaxBackoff: 5 * time.Minute}
	cmd := &cobra.Command{
		Use:   "watch <name>",
		Short: "Keep a vault in sync: push local changes as they happen and pull other devices' changes",
		Long: "Watch keeps a registered vault in sync until stopped with Ctrl+C.\n\n" +
			"It pushes local changes a few seconds after you stop editing, and checks\n" +
			"the server for other devices' changes every --interval. Each sync pulls\n" +
			"first, so changes from elsewhere are merged (with conflict copies if\n" +
			"needed) before anything is pushed. Network errors are retried.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.Interval <= 0 || opts.Debounce <= 0 {
				return errors.New("--interval and --debounce must be positive")
			}
			opts.MaxDelay = max(opts.Debounce, time.Minute)

			s, err := openVault(args[0], cmd.OutOrStdout())
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			out := cmd.OutOrStdout()
			go func() {
				<-ctx.Done()
				stop() // a second Ctrl+C now ends the process at once
				fmt.Fprintln(out, "Stopping after the current sync; press Ctrl+C again to quit now.")
			}()

			fmt.Fprintf(out, "Watching vault %q in %s (Ctrl+C to stop)\n", s.name, s.path)
			err = (&watcher{s: s, opts: opts, out: out}).run(ctx)
			if err != nil {
				return errors.New(color.RedString("Stopped: %v", err))
			}
			fmt.Fprintln(out, "Stopped.")
			return nil
		},
	}
	cmd.Flags().DurationVar(&opts.Interval, "interval", time.Minute, "how often to check the server for changes from other devices")
	cmd.Flags().DurationVar(&opts.Debounce, "debounce", 5*time.Second, "how long to wait after the last local change before pushing")
	return cmd
}

type watcher struct {
	s    *vaultSession
	opts watchOptions
	out  io.Writer
}

func (w *watcher) logf(c func(string, ...any) string, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if c != nil {
		line = c("%s", line)
	}
	fmt.Fprintf(w.out, "%s %s\n", time.Now().Format("15:04:05"), line)
}

// run syncs once, then whenever the folder changes or the interval passes,
// until ctx is cancelled. It returns only on cancellation (nil) or on an
// error retrying cannot fix.
func (w *watcher) run(ctx context.Context) error {
	changed := make(chan struct{}, 1)
	if err := w.watchFolder(ctx, changed); err != nil {
		w.logf(color.YellowString, "Cannot watch the folder for changes (%v); checking every %s instead", err, w.opts.Interval)
	}

	var (
		poll        = time.NewTimer(0) // sync right away
		debounce    *time.Timer
		debounceC   <-chan time.Time
		firstChange time.Time
		backoff     time.Duration
	)
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil

		case <-changed:
			// Wait for the folder to go quiet, but not forever.
			if debounce == nil {
				firstChange = time.Now()
				debounce = time.NewTimer(w.opts.Debounce)
				debounceC = debounce.C
				continue
			}
			wait := min(w.opts.Debounce, w.opts.MaxDelay-time.Since(firstChange))
			debounce.Reset(max(wait, 0))
			continue

		case <-debounceC:
		case <-poll.C:
		}

		if debounce != nil {
			debounce.Stop()
			debounce, debounceC = nil, nil
		}

		err := w.syncOnce()
		next := w.opts.Interval
		switch {
		case err == nil:
			backoff = 0
		case errors.Is(err, ErrFatal):
			return err
		case errors.Is(err, ErrLocked):
			w.logf(color.YellowString, "Another potok command is syncing this vault; trying again shortly")
			next = w.opts.Debounce
		default:
			backoff = min(max(2*backoff, w.opts.Debounce), w.opts.MaxBackoff)
			next = min(backoff, w.opts.Interval)
			w.logf(color.RedString, "Sync failed, retrying in %s: %v", next, err)
		}
		poll.Reset(next)
	}
}

// syncOnce pulls, then pushes. If another device pushes in between, it pulls
// again, a few times at most.
func (w *watcher) syncOnce() error {
	for attempt := 0; attempt < 3; attempt++ {
		pulled, skipped, err := w.s.pull()
		switch {
		case errors.Is(err, errNotPushedYet):
		case err != nil:
			return fmt.Errorf("pull: %w", err)
		case !skipped:
			w.reportPull(pulled)
		}

		pushed, err := w.s.push()
		if errors.Is(err, ErrBehind) {
			continue // someone pushed after our pull; merge their changes first
		}
		if err != nil {
			return fmt.Errorf("push: %w", err)
		}
		if !pushed.NoChange {
			w.logf(color.GreenString, "Pushed %d changed file(s) (%d in vault)", pushed.Uploaded, pushed.Files)
		}
		for _, warning := range pushed.Warnings {
			w.logf(color.YellowString, "Warning: %s", warning)
		}
		return nil
	}
	return ErrBehind
}

func (w *watcher) reportPull(r pullResult) {
	for _, p := range r.Conflicts {
		w.logf(color.YellowString, "Conflict: changed here and on another device; the other version is in %s", p)
	}
	for _, k := range r.Kept {
		w.logf(color.YellowString, "Kept %s", k)
	}
	for _, s := range r.Skipped {
		w.logf(color.YellowString, "Skipped %s", s)
	}
	if len(r.Written)+len(r.Deleted) > 0 {
		w.logf(color.GreenString, "Pulled %d updated and %d deleted file(s)", len(r.Written), len(r.Deleted))
	}
}

// watchFolder signals changed whenever something under the vault folder
// changes. fsnotify does not watch subfolders, so each one is added, including
// those created later.
func (w *watcher) watchFolder(ctx context.Context, changed chan<- struct{}) error {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	if err := addTree(fw, w.s.path); err != nil {
		fw.Close()
		return err
	}

	go func() {
		defer fw.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-fw.Events:
				if !ok {
					return
				}
				if vault.Ignored(filepath.Base(ev.Name)) || ev.Op == fsnotify.Chmod {
					continue
				}
				if ev.Op.Has(fsnotify.Create) {
					if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
						_ = addTree(fw, ev.Name)
					}
				}
				select {
				case changed <- struct{}{}:
				default: // a signal is already pending
				}
			case err, ok := <-fw.Errors:
				if !ok {
					return
				}
				// Usually an overflow: changes may have been missed, so sync.
				w.logf(color.YellowString, "Folder watcher: %v", err)
				select {
				case changed <- struct{}{}:
				default:
				}
			}
		}
	}()
	return nil
}

// addTree watches dir and every folder below it.
func addTree(fw *fsnotify.Watcher, dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == dir {
				return err
			}
			return nil // vanished meanwhile
		}
		if !d.IsDir() {
			return nil
		}
		if path != dir && vault.Ignored(d.Name()) {
			return filepath.SkipDir
		}
		return fw.Add(path)
	})
}
