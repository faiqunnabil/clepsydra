// SPDX-License-Identifier: Apache-2.0

// Command sim runs open-loop load scenarios against a simulated server
// protected by different clepsydra configurations, and writes per-second
// CSV data and a Markdown summary.
//
//	go run . -scenario S2
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"time"
)

func main() {
	if err := runMain(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runMain(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("sim", flag.ContinueOnError)
	scenarioFlag := fs.String("scenario", "all", "scenario to run: S1 to S5, or all")
	configFlag := fs.String("config", strings.Join(configs, ","), "comma-separated configs to compare")
	out := fs.String("out", "results", "directory for CSV and Markdown results")
	workers := fs.Int("workers", 32, "simulated server workers")
	median := fs.Duration("median", 20*time.Millisecond, "median service time")
	sigma := fs.Float64("sigma", 0.4, "lognormal sigma of the service time")
	scale := fs.Float64("scale", 1, "scenario time multiplier; below 1 for quick runs")
	replot := fs.Bool("replot", false, "redraw charts from existing CSV files without running")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *workers < 1 || *median <= 0 || *sigma < 0 || *scale <= 0 {
		return errors.New("workers, median and scale must be positive and sigma non-negative")
	}
	selected := scenarios
	if *scenarioFlag != "all" {
		i := slices.IndexFunc(scenarios, func(s scenario) bool { return strings.EqualFold(s.id, *scenarioFlag) })
		if i < 0 {
			return fmt.Errorf("unknown scenario %q", *scenarioFlag)
		}
		selected = scenarios[i : i+1]
	}
	names := strings.Split(*configFlag, ",")
	if err := os.MkdirAll(*out, 0o750); err != nil {
		return err
	}
	root, err := os.OpenRoot(*out)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	capacity := newServer(*workers, *median, *sigma).capacity()
	for _, sc := range selected {
		if *replot {
			if err := replotScenario(sc, capacity, root); err != nil {
				return fmt.Errorf("%s: %w", sc.id, err)
			}
			continue
		}
		if err := runScenario(sc, names, *workers, *median, *sigma, *scale, root, stdout); err != nil {
			return fmt.Errorf("%s: %w", sc.id, err)
		}
	}
	return nil
}

func runScenario(sc scenario, names []string, workers int, median time.Duration, sigma, scale float64, out *os.Root, stdout io.Writer) (err error) {
	csvFile, err := out.Create(sc.id + ".csv")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, csvFile.Close()) }()

	seconds := int(sc.duration / time.Second)
	var rows []summary
	var all []series
	var capacity float64
	for i, name := range names {
		srv := newServer(workers, median, sigma)
		capacity = srv.capacity()
		var perClient int64
		if sc.abuse && name != "none" {
			// Five times a normal client's share, a tenth of the abuser's.
			perClient = int64(capacity * 0.5 / normalClients * 5)
		}
		h, shedder, err := protect(name, srv, perClient)
		if err != nil {
			return err
		}
		log.Printf("%s %s: running %v", sc.id, name, time.Duration(float64(sc.duration)*scale))
		samples, ticks := run(sc, srv, h, shedder, scale)
		secs := perSecond(samples, seconds)
		if err := writeCSV(csvFile, name, secs, ticks, i == 0); err != nil {
			return err
		}
		rows = append(rows, summarize(name, sc, scale, samples, secs))
		all = append(all, series{config: name, secs: secs, ticks: ticks})
	}
	if err := writeFile(out, sc.id+".svg", func(w io.Writer) error { return writeChart(w, sc, capacity, all) }); err != nil {
		return err
	}

	mdFile, err := out.Create(sc.id + ".md")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, mdFile.Close()) }()
	return writeTable(io.MultiWriter(stdout, mdFile), sc, capacity, rows)
}

func replotScenario(sc scenario, capacity float64, out *os.Root) error {
	f, err := out.Open(sc.id + ".csv")
	if err != nil {
		return err
	}
	all, err := readCSV(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return writeFile(out, sc.id+".svg", func(w io.Writer) error { return writeChart(w, sc, capacity, all) })
}

func writeFile(out *os.Root, name string, write func(io.Writer) error) error {
	f, err := out.Create(name)
	if err != nil {
		return err
	}
	return errors.Join(write(f), f.Close())
}
