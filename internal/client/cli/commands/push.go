package commands

import (
	"errors"
	"fmt"
	"time"

	"github.com/fatih/color"
	"github.com/mtiluk/potok/internal/client/config"
	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/secrets"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/spf13/cobra"
)

func NewPushCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "push <name>",
		Short: "Encrypt and upload a registered vault's files to the server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			cfg, err := config.Load()
			if errors.Is(err, config.ErrNotFound) {
				return errors.New(color.RedString("Not initialised, run `potok init` first"))
			}
			if err != nil {
				return err
			}

			v, ok := cfg.Vault(name)
			if !ok {
				return errors.New(color.RedString("Vault %q is not registered locally, run `potok vault-add %s` first", name, name))
			}

			apiKey, err := secrets.Get(secrets.APIKey)
			if err != nil {
				return errors.New(color.RedString("Error getting API key: %v", err))
			}

			passphrase, err := secrets.Get(secrets.VaultKeyName(name))
			if err != nil {
				return errors.New(color.RedString("No stored passphrase for vault %q: %v", name, err))
			}

			client := transport.New(cfg.ServerURL, apiKey)

			remote, err := client.GetOrCreateVault(name)
			if err != nil {
				return err
			}

			key, err := crypto.DeriveKey([]byte(passphrase), remote.KDFSalt, remote.KDFParams())
			if err != nil {
				return errors.New(color.RedString("Refusing the server's key derivation settings for vault %q: %v", name, err))
			}

			var result pushResult
			if remote.KDFParams().NeedsUpgrade() {
				// Vaults made before per-vault settings need 2 GiB of memory
				// to unlock. Move this one to the lighter defaults, once.
				fmt.Println(color.YellowString("Upgrading vault %q to lighter key derivation (64 MiB instead of 2 GiB). Every file is uploaded again, once.", name))
				result, err = rekeyVaultFiles(client, name, v.Path, key, []byte(passphrase), v.ManifestGeneration)
			} else {
				result, err = pushVaultFiles(client, name, v.Path, key, v.ManifestGeneration)
			}
			if err != nil {
				if errors.Is(err, transport.ErrConflict) || errors.Is(err, ErrRollback) || errors.Is(err, ErrBehind) {
					return errors.New(color.RedString(err.Error()))
				}
				return err
			}

			now := time.Now()
			v.ManifestGeneration = result.Generation
			v.LastSyncedAt = &now
			if err := config.Save(cfg); err != nil {
				return fmt.Errorf("pushed, but failed to record the sync locally: %w", err)
			}

			if err := saveSyncState(name, result.State); err != nil {
				return fmt.Errorf("pushed, but failed to record the sync locally: %w", err)
			}

			for _, w := range result.Warnings {
				fmt.Println(color.YellowString("Warning: %s", w))
			}
			fmt.Println(color.GreenString("Pushed vault %q: %d file(s), %d changed.", name, result.Files, result.Uploaded))
			return nil
		},
	}
}
