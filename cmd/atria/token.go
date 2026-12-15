package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"atria/internal/auth"
	"atria/internal/cli"
)

var (
	tokenScopes []string
	tokenDays   int
)

var tokenCmd = &cobra.Command{
	Use:               "token",
	Short:             "API tokens for agents and scripts",
	PersistentPreRunE: RequireUserContext,
}

func scopeCatalog() string {
	names := make([]string, len(auth.AllScopes))
	for i, s := range auth.AllScopes {
		names[i] = "  " + string(s)
	}
	return strings.Join(names, "\n")
}

var tokenCreateCmd = &cobra.Command{
	Use:   "create <name> --scope=SCOPE... [--days=90]",
	Short: "Creates a token and prints it once",
	Long: `Creates an API token for the user. Atria prints the token once and stores
only its hash: copy it into the agent or script right away.

A write scope includes the read scope of the same kind. No token can delete
entities, change visibility, manage tokens or administer Atria.

Scopes:
` + scopeCatalog(),
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		scopes, err := auth.ParseScopes(tokenScopes)
		if err != nil {
			return err
		}
		ttl := time.Duration(tokenDays) * 24 * time.Hour
		secret, tok, err := auth.CreateToken(app.Ctx, app.DB, app.Owner.ID, args[0], scopes, ttl)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "✅ Token %s  %s  expires %s\n", ShortID(tok.ID), tok.Name, tok.ExpiresAt.Local().Format("2006-01-02"))
		fmt.Fprintf(out, "Scopes: %s\n\n", strings.Join(scopeStrings(tok.Scopes), ", "))
		fmt.Fprintln(out, secret)
		fmt.Fprintln(out, "\nAtria shows this token only now. Store it in a safe place.")
		return nil
	},
}

var tokenListCmd = &cobra.Command{
	Use:   "list",
	Short: "Lists the user's tokens, revoked and expired included",
	RunE: func(cmd *cobra.Command, args []string) error {
		list, err := auth.ListTokens(app.Ctx, app.DB, app.Owner.ID)
		if err != nil {
			return err
		}
		now := time.Now()
		rows := make([][]string, 0, len(list))
		for _, t := range list {
			status := t.Status(now)
			if t.ExpiresSoon(now) {
				status = "expires soon"
			}
			lastUsed := "never"
			if t.LastUsedAt != nil {
				lastUsed = t.LastUsedAt.Local().Format("2006-01-02 15:04")
			}
			rows = append(rows, []string{
				FormatID(t.ID, showLong), t.Name, t.Prefix + "…",
				strings.Join(scopeStrings(t.Scopes), ","), status,
				t.ExpiresAt.Local().Format("2006-01-02"), lastUsed,
			})
		}
		return cli.Render(cmd.OutOrStdout(), listFormat,
			[]string{"ID", "NAME", "PREFIX", "SCOPES", "STATUS", "EXPIRES", "LAST USED"}, rows, list)
	},
}

var tokenRevokeCmd = &cobra.Command{
	Use:   "revoke <token>",
	Short: "Revokes a token by its ID, short ID or name",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		tok, err := resolveToken(args[0])
		if err != nil {
			return err
		}
		if err := auth.RevokeToken(app.Ctx, app.DB, app.Owner.ID, tok.ID); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Revoked token %s  %s\n", ShortID(tok.ID), tok.Name)
		return nil
	},
}

// resolveToken finds a token of the user that is not revoked by its full
// ID, its short ID or its exact name.
func resolveToken(identifier string) (*auth.Token, error) {
	list, err := auth.ListTokens(app.Ctx, app.DB, app.Owner.ID)
	var matches []auth.Token
	for _, t := range list {
		if t.RevokedAt != nil {
			continue
		}
		if t.ID.String() == identifier || ShortID(t.ID) == identifier || t.Name == identifier {
			matches = append(matches, t)
		}
	}
	return resolveSingle(identifier, matches, err, "token", func(t auth.Token) string {
		return fmt.Sprintf("%s  %s", ShortID(t.ID), t.Name)
	})
}

func scopeStrings(scopes []auth.Scope) []string {
	out := make([]string, len(scopes))
	for i, s := range scopes {
		out[i] = string(s)
	}
	return out
}

func init() {
	tokenCreateCmd.Flags().StringSliceVar(&tokenScopes, "scope", nil, "scope to permit; repeat or separate with commas")
	tokenCreateCmd.Flags().IntVar(&tokenDays, "days", int(auth.DefaultTokenTTL.Hours()/24), "days until the token expires (at most 365)")
	_ = tokenCreateCmd.MarkFlagRequired("scope")
	tokenListCmd.Flags().BoolVarP(&showLong, "long", "l", false, "Show full UUIDs")
	tokenListCmd.Flags().StringVarP(&listFormat, "format", "f", "table", "Output format (table, json, csv, html)")
	tokenCmd.AddCommand(tokenCreateCmd, tokenListCmd, tokenRevokeCmd)
	rootCmd.AddCommand(tokenCmd)
}
