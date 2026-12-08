package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fatih/color"
	"github.com/mtiluk/potok/internal/client/config"
	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/secrets"
	"github.com/mtiluk/potok/internal/client/transport"
)

// errNotPushedYet means the vault does not exist on the server yet.
var errNotPushedYet = errors.New("vault has not been pushed to the server yet")

// ErrFatal marks errors that retrying cannot fix (wrong passphrase, a server
// serving old or unsafe data); watch stops on them.
var ErrFatal = errors.New("cannot continue")

// vaultSession is everything needed to sync one registered vault.
type vaultSession struct {
	name       string
	path       string
	client     *transport.Client
	passphrase []byte
	out        io.Writer

	// The derived key is cached, because deriving it takes real memory and
	// time and watch syncs often. It is reused only for the same settings.
	keySalt   []byte
	keyParams crypto.KDFParams
	key       []byte
}

// openVault loads the config and secrets for a registered vault.
func openVault(name string, out io.Writer) (*vaultSession, error) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		return nil, errors.New(color.RedString("Not initialised, run `potok init` first"))
	}
	if err != nil {
		return nil, err
	}

	v, ok := cfg.Vault(name)
	if !ok {
		return nil, errors.New(color.RedString("Vault %q is not registered locally, run `potok vault-add %s` first", name, name))
	}

	apiKey, err := secrets.Get(secrets.APIKey)
	if err != nil {
		return nil, errors.New(color.RedString("Error getting API key: %v", err))
	}

	passphrase, err := secrets.Get(secrets.VaultKeyName(name))
	if err != nil {
		return nil, errors.New(color.RedString("No stored passphrase for vault %q: %v", name, err))
	}

	return &vaultSession{
		name:       name,
		path:       v.Path,
		client:     transport.New(cfg.ServerURL, apiKey),
		passphrase: []byte(passphrase),
		out:        out,
	}, nil
}

func (s *vaultSession) deriveKey(remote transport.Vault) ([]byte, error) {
	if s.key != nil && bytes.Equal(s.keySalt, remote.KDFSalt) && s.keyParams == remote.KDFParams() {
		return s.key, nil
	}
	key, err := crypto.DeriveKey(s.passphrase, remote.KDFSalt, remote.KDFParams())
	if err != nil {
		return nil, fmt.Errorf("%w: refusing the server's key derivation settings for vault %q: %v", ErrFatal, s.name, err)
	}
	s.key, s.keySalt, s.keyParams = key, remote.KDFSalt, remote.KDFParams()
	return key, nil
}

// lastSynced returns the generation and sync state this device last recorded.
// The config is read fresh, because another potok command may have changed it.
func (s *vaultSession) lastSynced() (int64, *syncState, error) {
	cfg, err := config.Load()
	if err != nil {
		return 0, nil, err
	}
	v, ok := cfg.Vault(s.name)
	if !ok {
		return 0, nil, fmt.Errorf("%w: vault %q is no longer registered on this device", ErrFatal, s.name)
	}
	state, err := loadSyncState(s.name)
	if err != nil {
		return 0, nil, err
	}
	return v.ManifestGeneration, state, nil
}

// record saves what this device and the server now agree on.
func (s *vaultSession) record(generation int64, state syncState) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	v, ok := cfg.Vault(s.name)
	if !ok {
		return fmt.Errorf("%w: vault %q is no longer registered on this device", ErrFatal, s.name)
	}
	now := time.Now()
	v.ManifestGeneration = generation
	v.LastSyncedAt = &now
	if err := config.Save(cfg); err != nil {
		return fmt.Errorf("failed to record the sync locally: %w", err)
	}
	if err := saveSyncState(s.name, state); err != nil {
		return fmt.Errorf("failed to record the sync locally: %w", err)
	}
	return nil
}

// push uploads local changes, upgrading a legacy vault's key derivation first
// if needed. It does nothing if the server already matches the folder.
func (s *vaultSession) push() (pushResult, error) {
	release, err := lockVault(s.name)
	if err != nil {
		return pushResult{}, err
	}
	defer release()

	lastSeen, _, err := s.lastSynced()
	if err != nil {
		return pushResult{}, err
	}

	remote, err := s.client.GetOrCreateVault(s.name)
	if err != nil {
		return pushResult{}, err
	}
	key, err := s.deriveKey(remote)
	if err != nil {
		return pushResult{}, err
	}

	var result pushResult
	if remote.KDFParams().NeedsUpgrade() {
		// Vaults made before per-vault settings need 2 GiB of memory to
		// unlock. Move this one to the lighter defaults, once.
		fmt.Fprintln(s.out, color.YellowString("Upgrading vault %q to lighter key derivation (64 MiB instead of 2 GiB). Every file is uploaded again, once.", s.name))
		result, err = rekeyVaultFiles(s.client, s.name, s.path, key, s.passphrase, lastSeen)
	} else {
		result, err = pushVaultFiles(s.client, s.name, s.path, key, lastSeen)
	}
	if err != nil {
		return pushResult{}, err
	}

	if err := s.record(result.Generation, result.State); err != nil {
		return result, fmt.Errorf("pushed, but %w", err)
	}
	return result, nil
}

// pull merges the server's changes into the folder. Skipped reports that
// there was nothing to pull (no vault or manifest yet, or no new generation).
func (s *vaultSession) pull() (result pullResult, skipped bool, err error) {
	release, err := lockVault(s.name)
	if err != nil {
		return pullResult{}, false, err
	}
	defer release()

	lastSeen, state, err := s.lastSynced()
	if err != nil {
		return pullResult{}, false, err
	}

	remote, found, err := s.client.FetchVault(s.name)
	if err != nil {
		return pullResult{}, false, err
	}
	if !found {
		return pullResult{}, true, errNotPushedYet
	}

	// Nothing new on the server, and this device knows what it last synced:
	// there is nothing to merge.
	generation, err := s.client.CurrentManifestGeneration(s.name)
	if err != nil {
		return pullResult{}, false, err
	}
	if generation == 0 {
		return pullResult{}, true, nil
	}
	if generation == lastSeen && baseFor(state, lastSeen) != nil {
		return pullResult{}, true, nil
	}

	key, err := s.deriveKey(remote)
	if err != nil {
		return pullResult{}, false, err
	}

	result, err = pullVaultFiles(s.client, s.name, s.path, key, lastSeen, baseFor(state, lastSeen))
	if errors.Is(err, errNoManifest) {
		return pullResult{}, true, nil
	}
	if err != nil {
		return pullResult{}, false, err
	}

	if err := s.record(result.Generation, result.State); err != nil {
		return result, false, fmt.Errorf("pulled, but %w", err)
	}
	return result, false, nil
}

func printPushResult(out io.Writer, name string, r pushResult) {
	for _, w := range r.Warnings {
		fmt.Fprintln(out, color.YellowString("Warning: %s", w))
	}
	if r.NoChange {
		fmt.Fprintln(out, color.GreenString("Vault %q is already up to date on the server.", name))
		return
	}
	fmt.Fprintln(out, color.GreenString("Pushed vault %q: %d file(s), %d changed.", name, r.Files, r.Uploaded))
}

func printPullResult(out io.Writer, name string, r pullResult) {
	for _, p := range r.Deleted {
		fmt.Fprintln(out, color.YellowString("Deleted %s (deleted on another device)", p))
	}
	for _, p := range r.Conflicts {
		fmt.Fprintln(out, color.YellowString("Conflict: changed here and on another device; the other version is in %s", p))
	}
	for _, k := range r.Kept {
		fmt.Fprintln(out, color.YellowString("Kept %s", k))
	}
	for _, skipped := range r.Skipped {
		fmt.Fprintln(out, color.YellowString("Skipped %s", skipped))
	}
	fmt.Fprintln(out, color.GreenString("Pulled vault %q: %d file(s) updated, %d deleted, %d conflict(s).",
		name, len(r.Written), len(r.Deleted), len(r.Conflicts)))
	if len(r.Skipped) > 0 {
		fmt.Fprintln(out, color.YellowString("%d file(s) could not be stored on this computer; they are still safe on the server.", len(r.Skipped)))
	}
}

// ErrLocked means another potok process is syncing the same vault.
var ErrLocked = errors.New("another potok command is syncing this vault right now; try again in a moment")

// staleLockAge is how old a lock file must be before it is assumed to be
// left over from a crashed process. A live holder refreshes it well within.
const staleLockAge = 2 * time.Minute

// lockVault stops two potok processes (say, watch and a manual push) from
// syncing the same vault at once and mixing up its sync state. The lock is a
// file next to the vault's sync state, refreshed while held.
func lockVault(name string) (release func(), err error) {
	statePath, err := syncStatePath(name)
	if err != nil {
		return nil, err
	}
	path := statePath + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}

	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			stop := make(chan struct{})
			go func() {
				t := time.NewTicker(staleLockAge / 4)
				defer t.Stop()
				for {
					select {
					case <-stop:
						return
					case now := <-t.C:
						_ = os.Chtimes(path, now, now)
					}
				}
			}()
			return func() {
				close(stop)
				_ = os.Remove(path)
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, statErr := os.Stat(path)
		if statErr != nil || time.Since(info.ModTime()) < staleLockAge {
			return nil, ErrLocked
		}
		_ = os.Remove(path) // left behind by a crash; take it over
	}
	return nil, ErrLocked
}
