// Command demoseed loads a hand-authored Slack / Google Drive / Jira dataset
// into permissioned spaces under an org's DID on a local pear. See README.md.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed dataset/acme.yaml
var defaultManifest []byte

func main() {
	hc := &http.Client{Timeout: 2 * time.Minute}
	if err := run(context.Background(), os.Args[1:], os.Stdout, hc); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "demoseed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer, hc *http.Client) error {
	fs := flag.NewFlagSet("demoseed", flag.ContinueOnError)
	pear := fs.String("pear", "", "pear's origin, e.g. https://pear.local.habitat.network")
	org := fs.String("org", "", "the org to seed: its handle or DID")
	manifestPath := fs.String(
		"manifest",
		"",
		"manifest file (default: the built-in dataset/acme.yaml)",
	)
	cache := fs.String(
		"cache",
		"",
		"where downloaded documents are kept (default: ~/.cache/habitat/demoseed)",
	)
	dryRun := fs.Bool("dry-run", false, "print the planned spaces and stop; needs no -pear or -org")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*dryRun && (*pear == "" || *org == "") {
		return errors.New("-pear and -org are required (or pass -dry-run)")
	}

	var manifest *Manifest
	var err error
	if *manifestPath == "" {
		if manifest, err = Parse(defaultManifest); err != nil {
			return fmt.Errorf("built-in manifest: %w", err)
		}
	} else if manifest, err = Load(*manifestPath); err != nil {
		return err
	}

	if *cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("finding the default cache directory (pass -cache): %w", err)
		}
		*cache = filepath.Join(home, ".cache", "habitat", "demoseed")
	}
	// The cache mirrors the benchmark's generated_data/sources directory.
	sources := filepath.Join(*cache, "sources")
	if err := Fetch(ctx, hc, DatasetBaseURL, sources, manifest.DocumentPaths()); err != nil {
		return err
	}

	// Everything that can be wrong with the dataset is found here, before
	// the browser opens.
	desired, err := Build(manifest, sources)
	if err != nil {
		return err
	}
	if *dryRun {
		printPlan(stdout, desired)
		return nil
	}

	base := strings.TrimRight(*pear, "/")
	orgDID := *org
	if !strings.HasPrefix(orgDID, "did:") {
		orgDID, err = (&Client{Base: base, HTTP: hc}).ResolveHandle(ctx, *org)
		if err != nil {
			return fmt.Errorf("resolving %s: %w", *org, err)
		}
	}

	token, err := Authorize(ctx, AuthConfig{
		Pear:   base,
		OrgDID: orgDID,
		Scope:  Scope(orgDID),
		Open: func(u string) {
			_, _ = fmt.Fprintf(stdout,
				"Open this URL and approve as a member who is an admin of %s:\n\n  %s\n\n"+
					"Waiting up to 5 minutes for approval. To decline, press Ctrl-C here.\n\n",
				*org, u)
			openBrowser(u)
		},
		Timeout: 5 * time.Minute,
		HTTP:    hc,
	})
	if err != nil {
		return err
	}

	client := &Client{Base: base, Token: token, HTTP: hc}
	sum, err := Apply(ctx, client, orgDID, desired, stdout)
	printSummary(stdout, sum)
	return err
}

func printPlan(w io.Writer, d *Desired) {
	members, relations, records := 0, 0, 0
	for _, s := range d.Spaces {
		r := len(s.UserRelations) + len(s.SpaceRelations)
		_, _ = fmt.Fprintf(w, "%-70s %d members, %d relations, %d records\n",
			s.Ref, len(s.Members), r, len(s.Records))
		members += len(s.Members)
		relations += r
		records += len(s.Records)
	}
	_, _ = fmt.Fprintf(
		w,
		"\n%d spaces, %d members, %d relations, %d records. Nothing was written.\n",
		len(d.Spaces),
		members,
		relations,
		records,
	)
}

func printSummary(w io.Writer, s Summary) {
	_, _ = fmt.Fprintf(
		w,
		"\nSpaces: %d created, %d already present\n",
		s.SpacesCreated,
		s.SpacesExisting,
	)
	_, _ = fmt.Fprintf(w, "Members added: %d\nRelations set: %d\n", s.MembersAdded, s.RelationsSet)
	_, _ = fmt.Fprintf(w, "Records: %d created, %d updated, %d unchanged\n",
		s.RecordsCreated, s.RecordsUpdated, s.RecordsUnchanged)
	_, _ = fmt.Fprintf(w, "Total writes: %d\n", s.Writes())
}

// openBrowser tries the OS's opener. The URL has already been printed, so a
// failure here needs no report.
func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
