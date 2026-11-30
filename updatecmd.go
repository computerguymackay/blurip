package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/computerguymackay/blurip/internal/config"
	"github.com/computerguymackay/blurip/internal/keydb"
	"github.com/computerguymackay/blurip/internal/makemkv"
	"github.com/computerguymackay/blurip/internal/selfupdate"
	"github.com/computerguymackay/blurip/internal/store"
	"github.com/dustin/go-humanize"
)

const updateUsage = `Usage: blurip update [-c|--check] [-f|--force]
       blurip update keys [-l|--language LANG] [-d|--dir DIR] [-c|--check] [-f|--force]

blurip update replaces this blurip with the latest release from GitHub,
after checking the download against the release's checksums. A blurip
that is already running carries on with the old one until restarted.

  -c, --check   only say whether there is a newer release, and what's in it
  -f, --force   install the latest release even if this one is as new (or
                is a development build)

blurip update keys downloads the AACS key database (KEYDB.cfg) from the
FindVUK online database (` + keydb.BaseURL + `) into MakeMKV's
folder, ~/.MakeMKV (the MakeMKV Flatpak uses it too), or the data folder
set in MakeMKV's preferences. MakeMKV uses it for Blu-rays and UHDs its
own keys don't open. The file it replaces is kept as KEYDB.cfg.bak.
Nothing is downloaded if the installed one is already up to date.

  -l, --language LANG  the language of the disc titles in it (default eng);
                       naming one always downloads. LANG is one of:
                       ` + "%s" + `
  -d, --dir DIR        install it in DIR instead of MakeMKV's folder
  -c, --check          only say whether the online database is newer
  -f, --force          download it even if the installed one is up to
                       date, and install it even if it has far fewer
                       discs than the installed one
`

func printUpdateUsage(w io.Writer) {
	fmt.Fprintf(w, updateUsage, strings.Join(keydb.LanguageCodes(), " "))
}

func userAgent() string {
	v := version
	if v == "" {
		v = "dev"
	}
	return "blurip/" + v
}

func runUpdate(dbPath string, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if len(args) > 0 {
		switch args[0] {
		case "keys", "key", "keydb":
			return runUpdateKeys(ctx, dbPath, args[1:], os.Stdout)
		case "help", "-h", "-help", "--help":
			printUpdateUsage(os.Stdout)
			return nil
		}
	}
	fl := flag.NewFlagSet("update", flag.ContinueOnError)
	fl.Usage = func() { printUpdateUsage(fl.Output()) }
	var check, force bool
	fl.BoolVar(&check, "check", false, "")
	fl.BoolVar(&check, "c", false, "")
	fl.BoolVar(&force, "force", false, "")
	fl.BoolVar(&force, "f", false, "")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		fl.Usage()
		return fmt.Errorf("unknown update %q (blurip update, or blurip update keys)", fl.Arg(0))
	}
	c := &selfupdate.Client{Agent: userAgent()}
	return updateBlurip(ctx, c, version, check, force, runtime.GOARCH, selfupdate.Executable, os.Stdout)
}

func updateBlurip(ctx context.Context, c *selfupdate.Client, cur string, check, force bool, arch string, exe func() (string, error), out io.Writer) error {
	rel, err := c.Latest(ctx)
	if err != nil {
		return err
	}
	latest, ok := selfupdate.ParseVersion(rel.Tag)
	if !ok {
		return fmt.Errorf("the latest release's version %q isn't one blurip understands", rel.Tag)
	}
	have, known := selfupdate.ParseVersion(cur)
	if known {
		fmt.Fprintf(out, "This is blurip %s; the latest release is %s.\n", cur, rel.Tag)
	} else {
		fmt.Fprintf(out, "This is a development build of blurip; the latest release is %s.\n", rel.Tag)
	}
	newer := !known || selfupdate.Newer(latest, have)
	switch {
	case known && !newer && !force:
		if have.Local && have.Parts == latest.Parts {
			fmt.Fprintf(out, "This build is newer than %s: nothing to update.\n", rel.Tag)
		} else {
			fmt.Fprintln(out, "It's up to date.")
		}
		return nil
	case check:
		printNotes(out, rel)
		if known {
			fmt.Fprintln(out, "Run blurip update to install it.")
		} else {
			fmt.Fprintln(out, "Run blurip update --force to replace this build with it.")
		}
		return nil
	case !known && !force:
		fmt.Fprintln(out, "A development build is only replaced with --force: blurip update --force.")
		return nil
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("releases are only built for Linux; this is %s", runtime.GOOS)
	}
	path, err := exe()
	if err != nil {
		return fmt.Errorf("finding this blurip: %w", err)
	}
	fmt.Fprintf(out, "Downloading %s...\n", selfupdate.BinaryName(rel.Tag, arch))
	data, err := c.Fetch(ctx, rel, arch)
	if err != nil {
		return err
	}
	if err := selfupdate.Install(ctx, path, data); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("can't replace %s: you can't write to %s (run sudo blurip update, or move blurip somewhere of your own)", path, filepath.Dir(path))
		}
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	fmt.Fprintf(out, "Updated %s to %s.\n", path, rel.Tag)
	printNotes(out, rel)
	fmt.Fprintln(out, "A blurip that's already running (blurip -Q, blurip encode --wait) carries on with the old version until you restart it.")
	return nil
}

// printNotes prints a release's notes, without GitHub's changelog link.
func printNotes(out io.Writer, rel selfupdate.Release) {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(rel.Body, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "**Full Changelog**") || strings.TrimSpace(l) == "## What's new" {
			continue
		}
		lines = append(lines, l)
	}
	notes := strings.TrimSpace(strings.Join(lines, "\n"))
	if notes == "" {
		return
	}
	fmt.Fprintf(out, "\nWhat's new in %s:\n\n%s\n\n", rel.Tag, notes)
}

type keysOptions struct {
	lang      string
	langGiven bool
	dir       string
	check     bool
	force     bool
}

func runUpdateKeys(ctx context.Context, dbPath string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("update keys", flag.ContinueOnError)
	fl.Usage = func() { printUpdateUsage(fl.Output()) }
	o := keysOptions{lang: keydb.DefaultLanguage}
	fl.StringVar(&o.lang, "language", keydb.DefaultLanguage, "")
	fl.StringVar(&o.lang, "l", keydb.DefaultLanguage, "")
	fl.StringVar(&o.dir, "dir", "", "")
	fl.StringVar(&o.dir, "d", "", "")
	fl.BoolVar(&o.check, "check", false, "")
	fl.BoolVar(&o.check, "c", false, "")
	fl.BoolVar(&o.force, "force", false, "")
	fl.BoolVar(&o.force, "f", false, "")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		fl.Usage()
		return fmt.Errorf("unexpected %q", fl.Arg(0))
	}
	fl.Visit(func(f *flag.Flag) {
		if f.Name == "language" || f.Name == "l" {
			o.langGiven = true
		}
	})
	o.lang = strings.ToLower(strings.TrimSpace(o.lang))
	if _, ok := keydb.Languages[o.lang]; !ok {
		return fmt.Errorf("no key database in language %q: choose one of %s", o.lang, strings.Join(keydb.LanguageCodes(), ", "))
	}
	if o.dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if o.dir, err = keydb.FindDir(keydb.Dirs(home, makemkvFlatpak(ctx, dbPath))); err != nil {
			return err
		}
	} else if fi, err := os.Stat(o.dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s isn't a folder", o.dir)
	}
	c := &keydb.Client{Agent: userAgent()}
	return updateKeys(ctx, c, o, out)
}

// makemkvFlatpak returns the Flatpak app blurip runs MakeMKV as, if any.
// The database isn't created if it doesn't exist yet.
func makemkvFlatpak(ctx context.Context, dbPath string) string {
	if _, err := os.Stat(dbPath); err != nil {
		return makemkv.FlatpakApp
	}
	s, err := store.Open(ctx, dbPath)
	if err != nil {
		return makemkv.FlatpakApp
	}
	defer s.Close()
	cfg, err := config.Load(ctx, s)
	if err != nil {
		return makemkv.FlatpakApp
	}
	return makemkv.FlatpakAppOf(cfg.MakeMKVCon)
}

func describeKeys(info keydb.Info) string {
	s := humanize.Comma(int64(info.Entries)) + " discs"
	if !info.Created.IsZero() {
		s += ", made " + info.Created.Format("2 Jan 2006 15:04 UTC")
	}
	return s
}

func updateKeys(ctx context.Context, c *keydb.Client, o keysOptions, out io.Writer) error {
	path := keydb.Target(o.dir)
	cur, err := keydb.ParseFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(out, "MakeMKV has no key database yet: it will go in %s.\n", path)
	case err != nil:
		return fmt.Errorf("reading %s: %w", path, err)
	default:
		fmt.Fprintf(out, "Key database: %s (%s).\n", path, describeKeys(cur))
	}

	if !o.force && (o.check || !o.langGiven) {
		changed, err := c.Changed(ctx, o.lang)
		switch {
		case err != nil && o.check:
			return fmt.Errorf("asking the key database site when it last changed: %w", err)
		case err != nil:
			fmt.Fprintf(out, "Couldn't tell whether the online database is newer (%v): downloading it anyway.\n", err)
		case !cur.Created.IsZero() && !changed.After(cur.Created):
			fmt.Fprintf(out, "It's up to date: the online database last changed %s.\n", changed.Format("2 Jan 2006 15:04 UTC"))
			return nil
		case o.check:
			fmt.Fprintf(out, "The online database is newer: it last changed %s. Run blurip update keys to install it.\n", changed.Format("2 Jan 2006 15:04 UTC"))
			return nil
		}
	}
	if o.check {
		fmt.Fprintln(out, "Run blurip update keys to install the online database.")
		return nil
	}

	lang := keydb.Languages[o.lang]
	data, err := c.Download(ctx, o.lang, func(size int64) {
		if size > 0 {
			fmt.Fprintf(out, "Downloading the %s key database (%s)...\n", lang, humanize.Bytes(uint64(size)))
		} else {
			fmt.Fprintf(out, "Downloading the %s key database...\n", lang)
		}
	})
	if err != nil {
		return err
	}
	compare := cur
	if o.force {
		compare = keydb.Info{}
	}
	info, err := keydb.Check(data, compare)
	if err != nil {
		return err
	}
	backup, err := keydb.Install(path, data)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("can't write the key database to %s: you can't write to that folder", filepath.Dir(path))
		}
		return fmt.Errorf("installing the key database: %w", err)
	}
	msg := fmt.Sprintf("Installed %s: %s", path, describeKeys(info))
	if cur.Entries > 0 {
		msg += fmt.Sprintf(" (was %s)", humanize.Comma(int64(cur.Entries)))
	}
	fmt.Fprintln(out, msg+".")
	if backup != "" {
		fmt.Fprintf(out, "The one it replaced is %s.\n", backup)
	}
	fmt.Fprintln(out, "MakeMKV uses it from the next disc it opens.")
	return nil
}
