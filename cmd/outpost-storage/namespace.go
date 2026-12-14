package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/lmorchard/outpost-storage/internal/config"
	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/schema"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// cmdNamespace dispatches the namespace subcommands.
func cmdNamespace(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage namespace <add|list|show|set-site|delete> [flags]")
		return exitUsage
	}
	switch args[0] {
	case "add":
		return cmdNamespaceAdd(args[1:])
	case "list":
		return cmdNamespaceList(args[1:])
	case "show":
		return cmdNamespaceShow(args[1:])
	case "set-site":
		return cmdNamespaceSetSite(args[1:])
	case "delete":
		return cmdNamespaceDelete(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown namespace subcommand %q\n", args[0])
		return exitUsage
	}
}

// withStore is the shared boilerplate: parse common flags, load config, open the
// database. The returned cleanup is always safe to defer.
func withStore(common *commonFlags, fs *flag.FlagSet, args []string, name string) (*store.Store, context.Context, int, func()) {
	if err := fs.Parse(args); err != nil {
		return nil, nil, exitUsage, func() {}
	}
	cfg, code := common.loadConfig()
	if code != exitOK {
		return nil, nil, code, func() {}
	}

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "opening database: %v\n", err)
		return nil, nil, exitRuntime, func() {}
	}
	if _, err := st.Migrate(ctx); err != nil {
		st.Close()
		fmt.Fprintf(os.Stderr, "migrating: %v\n", err)
		return nil, nil, exitRuntime, func() {}
	}
	return st, ctx, exitOK, func() { st.Close() }
}

func cmdNamespaceAdd(args []string) int {
	fs := flag.NewFlagSet("namespace add", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)
	schemaPath := fs.String("schema", "", "path to a JSON Schema file (required)")
	preset := fs.String("preset", "", "visibility preset (required)")
	exclusive := fs.Bool("exclusive", false, "at most one record per item across members")
	siteURL := fs.String("site-url", "", "page this namespace's tokens are for, e.g. https://wishlist.lmorchard.com/ (required for the browser overlay)")
	var blindFlags stringSlice
	fs.Var(&blindFlags, "blind", "member display name to blind (repeatable)")

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage namespace add <name> --schema <file> --preset <preset> [--blind <name>]... [--exclusive]")
		return exitUsage
	}
	name := args[0]

	st, ctx, code, cleanup := withStore(common, fs, args[1:], "namespace add")
	defer cleanup()
	if code != exitOK {
		return code
	}

	if *schemaPath == "" || *preset == "" {
		fmt.Fprintln(os.Stderr, "both --schema and --preset are required")
		return exitUsage
	}

	document, err := os.ReadFile(*schemaPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reading schema: %v\n", err)
		return exitRuntime
	}
	// Compile here rather than at first write: a namespace whose schema is broken
	// must fail now, not accept everything until someone notices.
	if _, err := schema.Compile(document); err != nil {
		fmt.Fprintf(os.Stderr, "invalid schema: %v\n", err)
		return exitConflict
	}

	ns, err := st.CreateNamespace(ctx, store.NewNamespace{
		Name:       name,
		Preset:     *preset,
		SchemaJSON: string(document),
		BlindTo:    blindFlags,
		Exclusive:  *exclusive,
		SiteURL:    *siteURL,
	})
	if err != nil {
		if errors.Is(err, store.ErrNamespaceExists) {
			fmt.Fprintf(os.Stderr, "namespace %q already exists\n", name)
			return exitConflict
		}
		fmt.Fprintf(os.Stderr, "creating namespace: %v\n", err)
		return exitRuntime
	}

	fmt.Printf("created namespace %q (preset %s", ns.Name, ns.Preset)
	if ns.Exclusive {
		fmt.Print(", exclusive")
	}
	if len(ns.BlindTo) > 0 {
		fmt.Printf(", blind to %s", strings.Join(ns.BlindTo, ", "))
	}
	fmt.Println(")")
	return exitOK
}

func cmdNamespaceList(args []string) int {
	fs := flag.NewFlagSet("namespace list", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)

	st, ctx, code, cleanup := withStore(common, fs, args, "namespace list")
	defer cleanup()
	if code != exitOK {
		return code
	}

	list, err := st.Namespaces(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listing namespaces: %v\n", err)
		return exitRuntime
	}
	if len(list) == 0 {
		fmt.Println("no namespaces declared")
		return exitOK
	}

	fmt.Printf("%-24s %-26s %-9s %s\n", "NAME", "PRESET", "EXCLUSIVE", "BLIND TO")
	for _, ns := range list {
		blind := "-"
		if len(ns.BlindTo) > 0 {
			blind = strings.Join(ns.BlindTo, ",")
		}
		excl := "no"
		if ns.Exclusive {
			excl = "yes"
		}
		fmt.Printf("%-24s %-26s %-9s %s\n", ns.Name, ns.Preset, excl, blind)
	}
	return exitOK
}

func cmdNamespaceShow(args []string) int {
	fs := flag.NewFlagSet("namespace show", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage namespace show <name>")
		return exitUsage
	}
	name := args[0]

	st, ctx, code, cleanup := withStore(common, fs, args[1:], "namespace show")
	defer cleanup()
	if code != exitOK {
		return code
	}

	ns, err := st.Namespace(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNamespaceNotFound) {
			fmt.Fprintf(os.Stderr, "no such namespace: %s\n", name)
			return exitRuntime
		}
		fmt.Fprintf(os.Stderr, "loading namespace: %v\n", err)
		return exitRuntime
	}

	var pretty map[string]any
	if err := json.Unmarshal([]byte(ns.SchemaJSON), &pretty); err == nil {
		encoded, _ := json.MarshalIndent(pretty, "  ", "  ")
		ns.SchemaJSON = string(encoded)
	}

	fmt.Printf("name:       %s\n", ns.Name)
	fmt.Printf("preset:     %s\n", ns.Preset)
	fmt.Printf("exclusive:  %v\n", ns.Exclusive)
	fmt.Printf("blind_to:   %s\n", strings.Join(ns.BlindTo, ", "))
	// Shown explicitly, including when unset: without a site the browser overlay
	// cannot work, and that is invisible from the namespace list otherwise.
	site := ns.SiteURL
	if site == "" {
		site = "(unset -- browser overlay will not work)"
	}
	fmt.Printf("site_url:   %s\n", site)
	fmt.Printf("created_at: %s\n", ns.CreatedAt.Format("2006-01-02 15:04:05 MST"))
	fmt.Printf("schema:\n  %s\n", indentLines(ns.SchemaJSON, "  "))
	return exitOK
}

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines, "\n"+prefix)
}

// --- invite ----------------------------------------------------------------

func cmdInvite(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage invite <create|list|revoke> [flags]")
		return exitUsage
	}
	switch args[0] {
	case "create":
		return cmdInviteCreate(args[1:])
	case "list":
		return cmdInviteList(args[1:])
	case "revoke":
		return cmdInviteRevoke(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown invite subcommand %q\n", args[0])
		return exitUsage
	}
}

func cmdInviteCreate(args []string) int {
	fs := flag.NewFlagSet("invite create", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)
	displayName := fs.String("name", "", "display name for the invitee (required)")
	label := fs.String("label", "", "operator-facing label, e.g. Mom")
	code := fs.String("code", "", "optional code word required at exchange")

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage invite create <namespace> --name <display> [--label <text>] [--code <word>]")
		return exitUsage
	}
	namespace := args[0]

	st, ctx, code_, cleanup := withStore(common, fs, args[1:], "invite create")
	defer cleanup()
	if code_ != exitOK {
		return code_
	}

	if *displayName == "" {
		fmt.Fprintln(os.Stderr, "--name is required")
		return exitUsage
	}

	// Confirm the namespace exists before minting credentials for it.
	if _, err := st.Namespace(ctx, namespace); err != nil {
		if errors.Is(err, store.ErrNamespaceNotFound) {
			fmt.Fprintf(os.Stderr, "no such namespace: %s\n", namespace)
			return exitUsage
		}
		fmt.Fprintf(os.Stderr, "loading namespace: %v\n", err)
		return exitRuntime
	}

	cfg, codeErr := commonFlagsReuse(common)
	if codeErr != exitOK {
		return codeErr
	}
	blinder, err := identity.NewBlinder(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return exitConfig
	}

	memberID, err := identity.NewMemberID()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generating member id: %v\n", err)
		return exitRuntime
	}
	inviteID, err := identity.NewInviteID()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generating invite id: %v\n", err)
		return exitRuntime
	}
	secret, secretHash, err := blinder.NewInviteSecret()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generating secret: %v\n", err)
		return exitRuntime
	}

	codeHash := ""
	if *code != "" {
		codeHash, err = blinder.BlindSecret(*code)
		if err != nil {
			fmt.Fprintf(os.Stderr, "blinding code word: %v\n", err)
			return exitRuntime
		}
	}

	// The member row carries the pre-filled display name so the invitee never
	// types an identity the server has to trust.
	if _, err := st.CreateMember(ctx, store.NewMember{
		ID: memberID, Namespace: namespace, DisplayName: *displayName,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "creating member: %v\n", err)
		return exitRuntime
	}

	if _, err := st.CreateInvite(ctx, store.NewInvite{
		InviteID:   inviteID,
		Namespace:  namespace,
		MemberID:   memberID,
		SecretHash: secretHash,
		CodeHash:   codeHash,
		Label:      *label,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "creating invite: %v\n", err)
		return exitRuntime
	}

	// The URL goes to stdout so it can be piped into a message. The code word goes
	// to stderr so piping the URL cannot accidentally carry the word with it.
	fmt.Printf("https://outpost-storage.lmorchard.com/i/%s\n", secret)

	fmt.Fprintf(os.Stderr, "\ninvite_id: %s\n", inviteID)
	fmt.Fprintf(os.Stderr, "namespace: %s\n", namespace)
	fmt.Fprintf(os.Stderr, "member:    %s (%s)\n", *displayName, memberID)
	if *label != "" {
		fmt.Fprintf(os.Stderr, "label:     %s\n", *label)
	}
	if *code != "" {
		fmt.Fprintf(os.Stderr, "code word: %s\n", *code)
		fmt.Fprintf(os.Stderr, "\nThe URL above is the credential. The code word is a second\n"+
			"factor for identity, not for security: tell the invitee separately,\n"+
			"and do not store it.\n")
	}
	fmt.Fprintf(os.Stderr, "\nRevoke with: outpost-storage invite revoke %s\n", inviteID)
	return exitOK
}

func cmdInviteList(args []string) int {
	fs := flag.NewFlagSet("invite list", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage invite list <namespace>")
		return exitUsage
	}
	namespace := args[0]

	st, ctx, code, cleanup := withStore(common, fs, args[1:], "invite list")
	defer cleanup()
	if code != exitOK {
		return code
	}

	list, err := st.InvitesForNamespace(ctx, namespace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listing invites: %v\n", err)
		return exitRuntime
	}
	if len(list) == 0 {
		fmt.Printf("no invites for namespace %q\n", namespace)
		return exitOK
	}

	// Newest first, as the store returns them.
	fmt.Printf("%-18s %-18s %-8s %-10s %s\n", "INVITE ID", "LABEL", "CODE", "STATUS", "LAST USED")
	for _, inv := range list {
		label := inv.Label
		if label == "" {
			label = "-"
		}
		hasCode := "no"
		if inv.CodeHash != "" {
			hasCode = "yes"
		}
		status := "active"
		if !inv.RevokedAt.IsZero() {
			status = "revoked"
		}
		lastUsed := "never"
		if !inv.LastUsedAt.IsZero() {
			lastUsed = inv.LastUsedAt.Format("2006-01-02 15:04")
		}
		fmt.Printf("%-18s %-18s %-8s %-10s %s\n", inv.InviteID, label, hasCode, status, lastUsed)
	}
	return exitOK
}

func cmdInviteRevoke(args []string) int {
	fs := flag.NewFlagSet("invite revoke", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage invite revoke <invite-id>")
		return exitUsage
	}
	inviteID := args[0]

	st, ctx, code, cleanup := withStore(common, fs, args[1:], "invite revoke")
	defer cleanup()
	if code != exitOK {
		return code
	}

	if err := st.RevokeInvite(ctx, inviteID); err != nil {
		if errors.Is(err, store.ErrInviteNotFound) {
			fmt.Fprintf(os.Stderr, "no such invite: %s\n", inviteID)
			return exitRuntime
		}
		fmt.Fprintf(os.Stderr, "revoking invite: %v\n", err)
		return exitRuntime
	}

	fmt.Printf("revoked invite %s\n", inviteID)
	fmt.Fprintln(os.Stderr, "Existing tokens issued from this invite are now invalid too.")
	return exitOK
}

// commonFlagsReuse resolves just the HMAC key for a command that already opened
// the store. Kept tiny and explicit rather than threading the whole config
// through every helper.
func commonFlagsReuse(c *commonFlags) ([]byte, int) {
	cfg, err := loadConfigOnly(c)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return nil, exitConfig
	}
	return cfg, exitOK
}

// loadConfigOnly resolves configuration without opening the database.
func loadConfigOnly(c *commonFlags) ([]byte, error) {
	cfg, err := config.Load(config.Flags{
		Addr:     c.addr,
		DBPath:   c.db,
		EnvFile:  c.envFile,
		LogLevel: c.logLevel,
	})
	if err != nil {
		return nil, err
	}
	return cfg.HMACKey, nil
}

// stringSlice is a repeatable string flag.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ",") }

func (s *stringSlice) Set(v string) error {
	if v == "" {
		return nil
	}
	*s = append(*s, v)
	return nil
}

// sortStrings is used by tests that need deterministic ordering.
func sortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func cmdNamespaceSetSite(args []string) int {
	fs := flag.NewFlagSet("namespace set-site", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)

	if len(args) < 2 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage namespace set-site <name> <url>")
		return exitUsage
	}
	name, siteURL := args[0], args[1]

	st, ctx, code, cleanup := withStore(common, fs, args[2:], "namespace set-site")
	defer cleanup()
	if code != exitOK {
		return code
	}

	if err := st.SetNamespaceSiteURL(ctx, name, siteURL); err != nil {
		if errors.Is(err, store.ErrNamespaceNotFound) {
			fmt.Fprintf(os.Stderr, "no such namespace: %s\n", name)
			return exitRuntime
		}
		fmt.Fprintf(os.Stderr, "setting site_url: %v\n", err)
		return exitRuntime
	}
	fmt.Printf("namespace %q now redirects sign-ins to %s\n", name, siteURL)
	return exitOK
}

func cmdNamespaceDelete(args []string) int {
	fs := flag.NewFlagSet("namespace delete", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)
	yes := fs.Bool("yes", false, "confirm deletion; without it nothing is removed")

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: outpost-storage namespace delete <name> --yes")
		return exitUsage
	}
	name := args[0]

	st, ctx, code, cleanup := withStore(common, fs, args[1:], "namespace delete")
	defer cleanup()
	if code != exitOK {
		return code
	}

	// Show what would go before doing it. A namespace delete takes every record
	// with it, including claims somebody made, so the blast radius should be
	// legible before the flag is supplied.
	ns, err := st.Namespace(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNamespaceNotFound) {
			fmt.Fprintf(os.Stderr, "no such namespace: %s\n", name)
			return exitRuntime
		}
		fmt.Fprintf(os.Stderr, "loading namespace: %v\n", err)
		return exitRuntime
	}
	records, _ := st.CountRecords(ctx, name)

	if !*yes {
		fmt.Fprintf(os.Stderr, "refusing to delete namespace %q without --yes\n", name)
		fmt.Fprintf(os.Stderr, "  preset:  %s\n", ns.Preset)
		fmt.Fprintf(os.Stderr, "  records: %d (claims, notes -- all of it)\n", records)
		fmt.Fprintf(os.Stderr, "\nThis also invalidates every invite and token in the namespace.\n")
		return exitUsage
	}

	if err := st.DeleteNamespace(ctx, name); err != nil {
		fmt.Fprintf(os.Stderr, "deleting namespace: %v\n", err)
		return exitRuntime
	}
	fmt.Printf("deleted namespace %q and %d record(s)\n", name, records)
	return exitOK
}
