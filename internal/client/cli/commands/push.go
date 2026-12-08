package commands

import (
	"errors"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

func NewPushCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "push <name>",
		Short: "Encrypt and upload a registered vault's changes to the server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			s, err := openVault(name, cmd.OutOrStdout())
			if err != nil {
				return err
			}
			result, err := s.push()
			if err != nil {
				return errors.New(color.RedString(err.Error()))
			}
			printPushResult(cmd.OutOrStdout(), name, result)
			return nil
		},
	}
}
