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

func NewPullCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pull <name>",
		Short: "Download and decrypt a registered vault's files from the server",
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

			remote, found, err := client.FetchVault(name)
			if err != nil {
				return err
			}
			if !found {
				return errors.New(color.RedString("Vault %q has not been pushed to the server yet", name))
			}

			key, err := crypto.DeriveKey([]byte(passphrase), remote.KDFSalt, remote.KDFParams())
			if err != nil {
				return errors.New(color.RedString("Refusing the server's key derivation settings for vault %q: %v", name, err))
			}

			state, err := loadSyncState(name)
			if err != nil {
				return err
			}

			result, err := pullVaultFiles(client, name, v.Path, key, v.ManifestGeneration, baseFor(state, v.ManifestGeneration))
			if errors.Is(err, errNoManifest) {
				fmt.Println(color.YellowString("Vault %q has no manifest yet - nothing to pull.", name))
				return nil
			}
			if err != nil {
				return errors.New(color.RedString(err.Error()))
			}

			now := time.Now()
			v.ManifestGeneration = result.Generation
			v.LastSyncedAt = &now
			if err := config.Save(cfg); err != nil {
				return fmt.Errorf("pulled, but failed to record the sync locally: %w", err)
			}

			if err := saveSyncState(name, result.State); err != nil {
				return fmt.Errorf("pulled, but failed to record the sync locally: %w", err)
			}

			for _, p := range result.Deleted {
				fmt.Println(color.YellowString("Deleted %s (deleted on another device)", p))
			}
			for _, p := range result.Conflicts {
				fmt.Println(color.YellowString("Conflict: changed here and on another device; the other version is in %s", p))
			}
			for _, k := range result.Kept {
				fmt.Println(color.YellowString("Kept %s", k))
			}
			for _, skipped := range result.Skipped {
				fmt.Println(color.YellowString("Skipped %s", skipped))
			}
			fmt.Println(color.GreenString("Pulled vault %q: %d file(s) updated, %d deleted, %d conflict(s).",
				name, len(result.Written), len(result.Deleted), len(result.Conflicts)))
			if len(result.Skipped) > 0 {
				fmt.Println(color.YellowString("%d file(s) could not be stored on this computer; they are still safe on the server.", len(result.Skipped)))
			}
			return nil
		},
	}
}
