package commands

import (
	"errors"
	"fmt"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

func NewPullCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pull <name>",
		Short: "Download and merge a registered vault's changes from the server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			s, err := openVault(name, cmd.OutOrStdout())
			if err != nil {
				return err
			}
			result, skipped, err := s.pull()
			if errors.Is(err, errNotPushedYet) {
				return errors.New(color.RedString("Vault %q has not been pushed to the server yet", name))
			}
			if err != nil {
				return errors.New(color.RedString(err.Error()))
			}
			if skipped {
				fmt.Fprintln(cmd.OutOrStdout(), color.GreenString("Vault %q is already up to date.", name))
				return nil
			}
			printPullResult(cmd.OutOrStdout(), name, result)
			return nil
		},
	}
}
