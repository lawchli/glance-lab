package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func trainingCommand(command string, args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(errOut)
	run := flags.String("run", "", "run from /api/training/runs, or . when the directory is a run")
	source := flags.String("source", "", "source name (with --dir: tensorboard, jsonl, mlflow or wandb)")
	baseURL := flags.String("url", "http://127.0.0.1:8002", "collector base URL")
	dir := flags.String("dir", "", "read metrics directly from a source root or run directory")
	var tag *string
	var width, height *int
	if command == "plot" {
		tag = flags.String("tag", "", "tag to plot")
		width = flags.Int("width", 80, "plot width in terminal columns (20–240)")
		height = flags.Int("height", 16, "plot height in terminal rows (4–100)")
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *run == "" {
		return errors.New("provide --run (see --help)")
	}
	if command == "plot" {
		if *tag == "" {
			return errors.New("provide --tag (use tags to list available curves)")
		}
		if *width < 20 || *width > 240 || *height < 4 || *height > 100 {
			return errors.New("plot width must be 20–240 and height must be 4–100")
		}
	}
	var catalog TrainingSnapshot
	var local trainingCollector
	var fetch func(string, url.Values, any) error
	dirAlias := ""
	if *dir != "" {
		root, err := expandHome(*dir)
		if err != nil {
			return err
		}
		dirAlias = filepath.Base(filepath.Clean(root))
		types := []string{"tensorboard", "jsonl", "mlflow", "wandb"}
		if *source != "" {
			if trainingAdapters[*source] == nil {
				return errors.New("with --dir, --source must be tensorboard, jsonl, mlflow or wandb")
			}
			types = []string{*source}
		}
		configs := make([]TrainingConfig, 0, len(types))
		for _, kind := range types {
			configs = append(configs, TrainingConfig{Type: kind, Name: kind, Root: root})
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		catalog = local.sample(ctx, configs, time.Now())
	} else {
		base, err := url.Parse(*baseURL)
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
			return errors.New("--url must be a collector HTTP(S) base URL")
		}
		client := &http.Client{Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		fetch = func(endpoint string, q url.Values, value any) error {
			u := base.JoinPath("api", "training", endpoint)
			u.RawQuery = q.Encode()
			resp, err := client.Get(u.String())
			if err != nil {
				return fmt.Errorf("get training %s: %w", endpoint, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("training %s: HTTP %d", endpoint, resp.StatusCode)
			}
			return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(value)
		}
		if err := fetch("runs", nil, &catalog); err != nil {
			return err
		}
	}
	if !catalog.Available && catalog.Error != "" {
		return fmt.Errorf("training catalog unavailable: %s", terminalLabel(catalog.Error))
	}
	selected, err := findTrainingRun(catalog.Runs, *source, *run, dirAlias)
	if err != nil {
		return err
	}
	if command == "tags" {
		for _, candidate := range selected.Tags {
			if _, err := fmt.Fprintln(out, terminalLabel(candidate)); err != nil {
				return err
			}
		}
		return nil
	}
	key := trainingSeriesKey{selected.Source, selected.Run, *tag}
	limit := min(maxSeriesPoints, max(defaultSeriesPoints, *width*6))
	var series TrainingSeries
	if fetch != nil {
		q := url.Values{"source": {key.source}, "run": {key.run}, "tag": {key.tag}, "max_points": {strconv.Itoa(limit)}}
		if err := fetch("series", q, &series); err != nil {
			return err
		}
	} else {
		series = makeTrainingSeries(key, local.series[key], limit, 0)
	}
	if len(series.Points) == 0 {
		return errors.New("curve contains no points (use tags to list available curves)")
	}
	for i, point := range series.Points {
		if !isFinite(point.Value) || (i > 0 && point.Step <= series.Points[i-1].Step) {
			return errors.New("curve contains invalid or unordered points")
		}
	}
	_, err = io.WriteString(out, renderTrainingPlot(series, *width, *height))
	return err
}

func findTrainingRun(runs []TrainingRun, source, run, dirAlias string) (TrainingRun, error) {
	var matches []TrainingRun
	for _, candidate := range runs {
		if (source == "" || candidate.Source == source) && candidate.Run == run {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 0 && dirAlias != "" && run == dirAlias {
		return findTrainingRun(runs, source, ".", "")
	}
	switch len(matches) {
	case 0:
		return TrainingRun{}, fmt.Errorf("unknown run %q", run)
	case 1:
		return matches[0], nil
	default:
		var sources []string
		for _, match := range matches {
			sources = append(sources, terminalLabel(match.Source))
		}
		return TrainingRun{}, fmt.Errorf("ambiguous run %q, choose --source from: %s", run, strings.Join(sources, ", "))
	}
}

func terminalLabel(s string) string {
	s = stripANSI(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "\t", " ")
}

type plotPixel struct{ x, y int }

func renderTrainingPlot(series TrainingSeries, width, height int) string {
	first, last := series.Points[0], series.Points[len(series.Points)-1]
	low, high := first.Value, first.Value
	for _, point := range series.Points {
		low, high = min(low, point.Value), max(high, point.Value)
	}
	hiLabel, loLabel := strconv.FormatFloat(high, 'g', 5, 64), strconv.FormatFloat(low, 'g', 5, 64)
	padding := max(len(hiLabel), len(loLabel))
	columns := width - padding - 2
	grid := make([]byte, columns*height)
	dots := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	set := func(p plotPixel) {
		grid[p.y/4*columns+p.x/2] |= dots[p.y%4][p.x%2]
	}
	xRange := float64(uint64(last.Step) - uint64(first.Step))
	scale := max(math.Abs(high), math.Abs(low))
	valueRange := high - low
	px := func(p TrainingPoint) plotPixel {
		x, y := 0, (height*4-1)/2
		if xRange > 0 {
			x = int(math.Round(float64(uint64(p.Step)-uint64(first.Step)) / xRange * float64(columns*2-1)))
		}
		if high != low {
			var fraction float64
			if math.IsInf(valueRange, 0) {
				fraction = (high/scale - p.Value/scale) / (high/scale - low/scale)
			} else {
				fraction = (high - p.Value) / valueRange
			}
			y = int(math.Round(fraction * float64(height*4-1)))
		}
		return plotPixel{x, y}
	}
	prev := px(first)
	set(prev)
	for _, point := range series.Points[1:] {
		next := px(point)
		drawPlotLine(prev, next, set)
		prev = next
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s  %s  %s\n", terminalLabel(series.Source), terminalLabel(series.Run), terminalLabel(series.Tag))
	for y := 0; y < height; y++ {
		label := ""
		switch y {
		case 0:
			label = hiLabel
		case height - 1:
			label = loLabel
		}
		fmt.Fprintf(&text, "%*s │", padding, label)
		for _, cell := range grid[y*columns : (y+1)*columns] {
			if cell == 0 {
				text.WriteByte(' ')
			} else {
				text.WriteRune(0x2800 + rune(cell))
			}
		}
		text.WriteByte('\n')
	}
	fmt.Fprintf(&text, "%*s └%s\n", padding, "", strings.Repeat("─", columns))
	fmt.Fprintf(&text, "step %d … %d  |  value %.8g … %.8g\nlast %.8g at step %d\n", first.Step, last.Step, low, high, last.Value, last.Step)
	return text.String()
}

func drawPlotLine(from, to plotPixel, set func(plotPixel)) {
	dx := to.x - from.x
	dy := to.y - from.y
	sy := 1
	if dy < 0 {
		sy = -1
	} else {
		dy = -dy
	}
	err := dx + dy
	for {
		set(from)
		if from == to {
			return
		}
		twice := 2 * err
		if twice >= dy {
			err += dy
			from.x++
		}
		if twice <= dx {
			err += dx
			from.y += sy
		}
	}
}
