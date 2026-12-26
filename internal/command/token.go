package command

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Crank-Git/epochalypse/internal/owner"
)

func runToken(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		switch args[1] {
		case "create":
			return createToken(args[2:], stdout, stderr)
		case "list":
			return listTokens(args[2:], stdout, stderr)
		case "revoke":
			return revokeToken(args[2:], stderr)
		}
	}
	_, _ = fmt.Fprintln(stderr, "use token create, token list, or token revoke")
	return 2
}

func tokenFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet("token "+name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return flags, flags.String("state-dir", envDefault("EPOCHALYPSE_STATE_DIR", "var/state"), "State directory")
}

func createToken(args []string, stdout, stderr io.Writer) int {
	flags, state := tokenFlags("create", stderr)
	name := flags.String("name", "", "Token name")
	scopes := flags.String("scopes", "", "Comma-separated scopes")
	expiry := flags.String("expires-at", "", "Expiry in RFC 3339 format")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	expires, err := time.Parse(time.RFC3339, *expiry)
	if err != nil || flags.NArg() != 0 || *name == "" || *scopes == "" {
		_, _ = fmt.Fprintln(stderr, "set --name, --scopes, and a future --expires-at; use flags only")
		return 2
	}
	return withOwner(*state, stderr, func(store *owner.Store) error {
		grant, err := store.CreateToken(owner.TokenRequest{Name: *name, Scopes: strings.Split(*scopes, ","), ExpiresAt: expires}, time.Now())
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(grant)
	})
}

func listTokens(args []string, stdout, stderr io.Writer) int {
	flags, state := tokenFlags("list", stderr)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "use token list with --state-dir only")
		return 2
	}
	return withOwner(*state, stderr, func(store *owner.Store) error {
		tokens, err := store.Tokens()
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(tokens)
	})
}

func revokeToken(args []string, stderr io.Writer) int {
	flags, state := tokenFlags("revoke", stderr)
	id := flags.String("id", "", "Token identifier from token list")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *id == "" {
		_, _ = fmt.Fprintln(stderr, "set --id to an identifier from token list; use flags only")
		return 2
	}
	return withOwner(*state, stderr, func(store *owner.Store) error { return store.RevokeToken(*id) })
}

func withOwner(state string, stderr io.Writer, run func(*owner.Store) error) int {
	store, err := owner.Open(state)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = store.Close() }()
	if err := run(store); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		if errors.Is(err, owner.ErrTokenRequest) {
			return 2
		}
		return 1
	}
	return 0
}
