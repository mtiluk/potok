package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/fatih/color"
	"github.com/mtiluk/potok/internal/client/config"
	"github.com/mtiluk/potok/internal/client/secrets"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/spf13/cobra"
)

// doctor runs each check, reports it, and remembers whether any failed, so
// one problem does not hide the others.
type doctor struct {
	out    io.Writer
	failed int
}

func (d *doctor) pass(format string, args ...any) {
	fmt.Fprintln(d.out, color.GreenString("✓")+" "+fmt.Sprintf(format, args...))
}

func (d *doctor) warn(format string, args ...any) {
	fmt.Fprintln(d.out, color.YellowString("!")+" "+fmt.Sprintf(format, args...))
}

func (d *doctor) fail(format string, args ...any) {
	d.failed++
	fmt.Fprintln(d.out, color.RedString("✗")+" "+fmt.Sprintf(format, args...))
}

func NewDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check the config, the server, the API key and each vault",
		RunE: func(cmd *cobra.Command, args []string) error {
			d := &doctor{out: cmd.OutOrStdout()}
			d.run()
			if d.failed > 0 {
				return errors.New(color.RedString("%d check(s) failed", d.failed))
			}
			fmt.Fprintln(d.out, "All checks passed! You're good to go!")
			return nil
		},
	}
}

func (d *doctor) run() {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		d.fail("No config found; run `potok init` first")
		return
	}
	if err != nil {
		d.fail("Config could not be loaded: %v", err)
		return
	}
	d.pass("Config loaded (server %s)", cfg.ServerURL)

	client := transport.New(cfg.ServerURL, "")
	serverUp := d.checkHealth(client)

	online := false
	apiKey, err := secrets.Get(secrets.APIKey)
	switch {
	case err != nil:
		d.fail("No API key stored: %v", err)
	case serverUp:
		client = transport.New(cfg.ServerURL, apiKey)
		// Nothing on the server can be checked without a valid key.
		online = d.checkAPIKey(client)
	}

	for _, v := range cfg.Vaults {
		d.checkVault(client, v, online)
	}
	if len(cfg.Vaults) == 0 {
		d.warn("No vaults registered; add one with `potok vault-add`")
	}
}

func (d *doctor) checkHealth(client *transport.Client) bool {
	response, err := client.Request(http.MethodGet, "/health")
	if err != nil {
		d.fail("Server unreachable: %v", err)
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		d.fail("Server health check failed: %s", response.Status)
		return false
	}
	d.pass("Server is up")
	return true
}

func (d *doctor) checkAPIKey(client *transport.Client) bool {
	response, err := client.Request(http.MethodGet, "/me")
	if err != nil {
		d.fail("Could not check the API key: %v", err)
		return false
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		d.fail("API key rejected by the server; register again or store a valid key")
		return false
	default:
		d.fail("Could not check the API key: %s", response.Status)
		return false
	}
	var me struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(response.Body).Decode(&me); err != nil || me.Email == "" {
		d.pass("API key accepted")
	} else {
		d.pass("API key accepted (signed in as %s)", me.Email)
	}
	return true
}

func (d *doctor) checkVault(client *transport.Client, v config.Vault, online bool) {
	problems := []string{}

	if info, err := os.Stat(v.Path); err != nil {
		problems = append(problems, fmt.Sprintf("folder %s is missing", v.Path))
	} else if !info.IsDir() {
		problems = append(problems, fmt.Sprintf("%s is not a folder", v.Path))
	}

	if _, err := secrets.Get(secrets.VaultKeyName(v.Name)); err != nil {
		problems = append(problems, "no stored passphrase")
	}

	if len(problems) > 0 {
		d.fail("Vault %q: %s", v.Name, strings.Join(problems, "; "))
		return
	}

	if !online {
		d.pass("Vault %q: folder and passphrase OK (server not checked)", v.Name)
		return
	}

	remote, found, err := client.FetchVault(v.Name)
	switch {
	case err != nil:
		d.fail("Vault %q: could not check it on the server: %v", v.Name, err)
	case !found:
		d.warn("Vault %q: not on the server yet; `potok push %s` creates it", v.Name, v.Name)
	case remote.KDFParams().NeedsUpgrade():
		d.warn("Vault %q: uses the old 2 GiB key derivation; the next push upgrades it", v.Name)
	default:
		d.pass("Vault %q: OK", v.Name)
	}
}
