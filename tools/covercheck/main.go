// Command covercheck holds the module's test coverage to its floors: each
// package's, from a cover profile, to its floor in coverage.json, and the
// total to the file's total. A package with no floor fails too, so each
// new one is given one. With -update it raises the floors to what the
// profile measures, and never lowers one, so coverage only climbs.
//
// Each system has floors of its own, since some code runs only on its
// own: launchd, Seatbelt and notifications on a Mac. CI holds Linux's.
//
//	go test -coverprofile=cover.out ./...
//	go run ./tools/covercheck cover.out coverage.json
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const module = "github.com/jkjamies/agy-sdlc"

// floors are the coverage each package, by its path in the module, and
// the module as a whole may not fall below, in percent.
type floors struct {
	Total    float64            `json:"total"`
	Packages map[string]float64 `json:"packages"`
}

// file is coverage.json: floors for each system the tests run on.
type file map[string]floors

// counts are a package's statements, and those its tests ran.
type counts struct{ statements, covered int }

func (c counts) percent() float64 {
	if c.statements == 0 {
		return 100
	}
	return 100 * float64(c.covered) / float64(c.statements)
}

func main() {
	update := flag.Bool("update", false, "raise the floors to what the profile measures, never lowering one")
	goos := flag.String("os", runtime.GOOS, "the system whose floors hold: the one the tests ran on")
	flag.Parse()
	profile, floorsPath := "cover.out", "coverage.json"
	if flag.NArg() > 0 {
		profile = flag.Arg(0)
	}
	if flag.NArg() > 1 {
		floorsPath = flag.Arg(1)
	}
	if err := run(profile, floorsPath, *goos, *update, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "covercheck:", err)
		os.Exit(1)
	}
}

func run(profile, floorsPath, goos string, update bool, out io.Writer) error {
	f, err := os.Open(profile)
	if err != nil {
		return fmt.Errorf("no cover profile, which go test -coverprofile=%s ./... makes: %w", profile, err)
	}
	defer f.Close()
	pkgs, err := read(f)
	if err != nil {
		return fmt.Errorf("%s: %w", profile, err)
	}
	all := file{}
	b, err := os.ReadFile(floorsPath)
	switch {
	case errors.Is(err, os.ErrNotExist) && update:
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &all); err != nil {
			return fmt.Errorf("%s: %w", floorsPath, err)
		}
	}
	if update {
		all[goos] = raise(all[goos], pkgs)
		b, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(floorsPath, append(b, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s's floors raised in %s: total %.1f%%.\n", goos, floorsPath, all[goos].Total)
		return nil
	}
	fl, ok := all[goos]
	if !ok {
		fl = floors{}
		fmt.Fprintf(out, "%s has no floors in %s: go run ./tools/covercheck -update, on %s, gives it them\n", goos, floorsPath, goos)
	}
	return check(fl, pkgs, out)
}

// read sums a cover profile's blocks by package. A block that more than
// one test binary reports, as with -coverpkg, counts once, as covered if
// any covered it.
func read(r io.Reader) (map[string]counts, error) {
	type block struct {
		statements int
		covered    bool
	}
	blocks := map[string]block{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			if !strings.HasPrefix(line, "mode: ") {
				return nil, errors.New("it isn't a cover profile: it starts with no mode line")
			}
			continue
		}
		if line == "" {
			continue
		}
		// file.go:12.34,15.2 3 1
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.Contains(fields[0], ":") {
			return nil, fmt.Errorf("%q isn't a profile line", line)
		}
		n, err1 := strconv.Atoi(fields[1])
		hits, err2 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil || n < 0 || hits < 0 {
			return nil, fmt.Errorf("%q isn't a profile line", line)
		}
		b := blocks[fields[0]]
		b.statements = n
		b.covered = b.covered || hits > 0
		blocks[fields[0]] = b
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	pkgs := map[string]counts{}
	for at, b := range blocks {
		file, _, _ := strings.Cut(at, ":")
		pkg := strings.TrimPrefix(strings.TrimPrefix(path.Dir(file), module), "/")
		if pkg == "" {
			pkg = "."
		}
		c := pkgs[pkg]
		c.statements += b.statements
		if b.covered {
			c.covered += b.statements
		}
		pkgs[pkg] = c
	}
	if len(pkgs) == 0 {
		return nil, errors.New("it covers no package")
	}
	return pkgs, nil
}

// total is the module's coverage, over every package's statements.
func total(pkgs map[string]counts) float64 {
	var all counts
	for _, c := range pkgs {
		all.statements += c.statements
		all.covered += c.covered
	}
	return all.percent()
}

// down is p to a tenth, rounded down, as a floor is kept.
func down(p float64) float64 { return math.Floor(p*10) / 10 }

// raise is fl with each floor raised to what pkgs measure, a new package
// given its own, and a package gone dropped; none is lowered.
func raise(fl floors, pkgs map[string]counts) floors {
	out := floors{Total: math.Max(fl.Total, down(total(pkgs))), Packages: map[string]float64{}}
	for pkg, c := range pkgs {
		out.Packages[pkg] = math.Max(fl.Packages[pkg], down(c.percent()))
	}
	return out
}

// check says each package's coverage against its floor, and fails when any
// is under it, or has none, or the total is under the file's.
func check(fl floors, pkgs map[string]counts, out io.Writer) error {
	names := make([]string, 0, len(pkgs))
	for pkg := range pkgs {
		names = append(names, pkg)
	}
	sort.Strings(names)
	var bad []string
	for _, pkg := range names {
		got := pkgs[pkg].percent()
		floor, ok := fl.Packages[pkg]
		mark := ""
		switch {
		case !ok:
			mark = "  no floor: go run ./tools/covercheck -update gives it one"
			bad = append(bad, pkg+" has no floor")
		case got < floor:
			mark = "  under its floor"
			bad = append(bad, fmt.Sprintf("%s is at %.2f%%, under its floor of %.1f%%", pkg, got, floor))
		}
		fmt.Fprintf(out, "%-28s %6.2f%%  floor %5.1f%%%s\n", pkg, got, floor, mark)
	}
	t := total(pkgs)
	fmt.Fprintf(out, "%-28s %6.2f%%  floor %5.1f%%\n", "total", t, fl.Total)
	if t < fl.Total {
		bad = append(bad, fmt.Sprintf("the total is at %.2f%%, under its floor of %.1f%%", t, fl.Total))
	}
	if len(bad) > 0 {
		return fmt.Errorf("coverage fell: %s. Add tests; a floor only rises, with -update", strings.Join(bad, "; "))
	}
	return nil
}
