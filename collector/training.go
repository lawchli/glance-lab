package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxTrainingFiles    = 4096
	maxTrainingSlots    = 500_000
	maxTrainingTagBytes = 256
	trainingTagSlots    = 32
)

var errTrainingLimit = errors.New("training cache limit reached")

type TrainingConfig struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Root string `json:"root"`
}

type TrainingPoint struct {
	Step  int64   `json:"step"`
	Time  float64 `json:"time"`
	Value float64 `json:"value"`
}

type TrainingRun struct {
	Source    string   `json:"source"`
	Type      string   `json:"type"`
	Run       string   `json:"run"`
	Label     string   `json:"label,omitempty"`
	Tags      []string `json:"tags"`
	LastStep  int64    `json:"last_step"`
	UpdatedAt int64    `json:"updated_at"`
}

type TrainingSource struct {
	Status
	Name string `json:"name"`
	Type string `json:"type"`
}

type TrainingSnapshot struct {
	Status
	Sources []TrainingSource `json:"sources"`
	Runs    []TrainingRun    `json:"runs"`
}

type trainingEmitter func(tag string, point TrainingPoint) error
type trainingParser func(context.Context, io.Reader, string, trainingEmitter) error

type trainingAdapter func(rel string) (run, tag string, parse trainingParser)

var trainingAdapters = map[string]trainingAdapter{
	"tensorboard": func(rel string) (string, string, trainingParser) {
		if strings.HasPrefix(path.Base(rel), "events.out.tfevents.") {
			return path.Dir(rel), "", readTensorboard
		}
		return "", "", nil
	},
	"jsonl": func(rel string) (string, string, trainingParser) {
		switch path.Base(rel) {
		case "metrics.jsonl":
			return path.Dir(rel), "", readJSONMetrics
		case "metrics.csv":
			return path.Dir(rel), "", readCSVMetrics
		}
		return "", "", nil
	},
	"wandb": func(rel string) (string, string, trainingParser) {
		// <root>/wandb/{offline-,}run-<date>-<id>/run-<id>.wandb; the
		// latest-run symlink is skipped by the walk.
		if base := path.Base(rel); strings.HasPrefix(base, "run-") && strings.HasSuffix(base, ".wandb") {
			return path.Dir(rel), "", readWandb
		}
		return "", "", nil
	},
	"mlflow": func(rel string) (string, string, trainingParser) {
		parts := strings.SplitN(rel, "/", 4)
		if len(parts) == 4 && parts[2] == "metrics" {
			return parts[0] + "/" + parts[1], parts[3], readMLflowMetrics
		}
		if len(parts) >= 2 && parts[0] == "metrics" {
			return ".", strings.TrimPrefix(rel, "metrics/"), readMLflowMetrics
		}
		return "", "", nil
	},
}

type trainingFileKey struct{ source, file string }
type trainingSeriesKey struct{ source, run, tag string }
type trainingRunKey struct{ source, run string }

type trainingFile struct {
	info          os.FileInfo
	kind, run     string
	label         string
	tags          map[string][]TrainingPoint
	err           error
	slots, budget int
}

type trainingCollector struct {
	files  map[trainingFileKey]*trainingFile
	series map[trainingSeriesKey][]TrainingPoint
	runs   []TrainingRun
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func parseTrainingFile(ctx context.Context, f *os.File, info os.FileInfo, parse trainingParser, source TrainingConfig, run, tag string, budget int) *trainingFile {
	file := &trainingFile{info: info, kind: source.Type, run: run, tags: map[string][]TrainingPoint{}, budget: budget}
	ctx = withTrainingLabel(ctx, func(label string) { file.label = label })
	file.err = parse(ctx, io.NewSectionReader(f, 0, info.Size()), tag, func(tag string, point TrainingPoint) error {
		if tag == "" || len(tag) > maxTrainingTagBytes || !utf8.ValidString(tag) || strings.IndexFunc(tag, unicode.IsControl) >= 0 || !isFinite(point.Value) {
			return nil
		}
		if !isFinite(point.Time) {
			point.Time = 0
		}
		old, exists := file.tags[tag]
		cost := 1
		if !exists {
			cost += trainingTagSlots
		}
		if file.slots+cost > budget {
			return errTrainingLimit
		}
		file.slots += cost
		file.tags[tag] = append(old, point)
		return nil
	})
	return file
}

func buildTrainingSeries(files map[trainingFileKey]*trainingFile) (map[trainingSeriesKey][]TrainingPoint, []TrainingRun) {
	series := map[trainingSeriesKey][]TrainingPoint{}
	runs := map[trainingRunKey]*TrainingRun{}
	keys := make([]trainingFileKey, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b trainingFileKey) int {
		if a.source != b.source {
			return cmp.Compare(a.source, b.source)
		}
		return cmp.Compare(a.file, b.file)
	})
	for _, k := range keys {
		f := files[k]
		rk := trainingRunKey{k.source, f.run}
		r := runs[rk]
		if r == nil {
			r = &TrainingRun{Source: k.source, Type: f.kind, Run: f.run, Tags: []string{}, UpdatedAt: f.info.ModTime().Unix()}
			runs[rk] = r
		}
		r.UpdatedAt = max(r.UpdatedAt, f.info.ModTime().Unix())
		if f.label != "" {
			r.Label = f.label
		}
		for tag, points := range f.tags {
			sk := trainingSeriesKey{k.source, f.run, tag}
			series[sk] = append(series[sk], points...)
		}
	}
	for sk, points := range series {
		order := func(a, b TrainingPoint) int {
			if a.Step != b.Step {
				return cmp.Compare(a.Step, b.Step)
			}
			return cmp.Compare(a.Time, b.Time)
		}
		if !slices.IsSortedFunc(points, order) {
			slices.SortStableFunc(points, order)
		}
		unique := points[:0]
		for _, p := range points {
			if last := len(unique) - 1; last >= 0 && unique[last].Step == p.Step {
				unique[last] = p
			} else {
				unique = append(unique, p)
			}
		}
		series[sk] = unique
		r := runs[trainingRunKey{sk.source, sk.run}]
		lastStep := unique[len(unique)-1].Step
		if len(r.Tags) == 0 || lastStep > r.LastStep {
			r.LastStep = lastStep
		}
		r.Tags = append(r.Tags, sk.tag)
	}
	out := make([]TrainingRun, 0, len(runs))
	for _, r := range runs {
		slices.Sort(r.Tags)
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b TrainingRun) int {
		if a.UpdatedAt != b.UpdatedAt {
			return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
		}
		if a.Source != b.Source {
			return cmp.Compare(a.Source, b.Source)
		}
		return cmp.Compare(a.Run, b.Run)
	})
	return series, out
}

func (tc *trainingCollector) sample(ctx context.Context, configs []TrainingConfig, now time.Time) TrainingSnapshot {
	files := map[trainingFileKey]*trainingFile{}
	s := TrainingSnapshot{Status: bad("training disabled"), Sources: make([]TrainingSource, 0, len(configs))}
	remaining := maxTrainingSlots
	changed := tc.runs == nil
	for _, source := range configs {
		status := bad("training source unavailable")
		adapter := trainingAdapters[source.Type]
		root, err := os.OpenRoot(source.Root)
		if err == nil && adapter != nil {
			status = good(now)
			err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if walkErr != nil {
					status.Stale, status.Error = true, "training source scan incomplete"
					return nil
				}
				if entry.IsDir() || !entry.Type().IsRegular() {
					return nil
				}
				run, tag, parse := adapter(rel)
				if parse == nil {
					return nil
				}
				if len(files) >= maxTrainingFiles {
					return errTrainingLimit
				}
				info, err := entry.Info()
				if err != nil {
					status.Stale, status.Error = true, "training source scan incomplete"
					return nil
				}
				key := trainingFileKey{source.Name, rel}
				old := tc.files[key]
				file := old
				if old == nil || !os.SameFile(old.info, info) || old.info.Size() != info.Size() || !old.info.ModTime().Equal(info.ModTime()) || old.slots > remaining || (old.err == errTrainingLimit && old.budget != remaining) {
					f, opened, err := openRegular(root, rel)
					if err != nil {
						status.Stale, status.Error = true, "training file unavailable"
						return nil
					}
					file = parseTrainingFile(ctx, f, opened, parse, source, run, tag, remaining)
					f.Close()
					changed = true
				}
				if file.err != nil {
					status.Stale, status.Error = true, "training file parse incomplete"
					if file.err == errTrainingLimit {
						status.Error = errTrainingLimit.Error()
					}
				}
				files[key] = file
				remaining -= file.slots
				return nil
			})
			if err != nil {
				status.Stale, status.Error = true, "training source scan incomplete"
				if err == errTrainingLimit {
					status.Error = errTrainingLimit.Error()
				}
			}
		}
		if root != nil {
			root.Close()
		}
		s.Sources = append(s.Sources, TrainingSource{Status: status, Name: source.Name, Type: source.Type})
	}
	if len(configs) > 0 {
		s.Status = good(now)
		s.Available = false
		for _, source := range s.Sources {
			s.Available = s.Available || source.Available
			s.Stale = s.Stale || source.Stale
		}
		if s.Stale {
			s.Error = "one or more training sources unavailable or incomplete"
		}
		if !s.Available {
			s.UpdatedAt = 0
		}
	}
	if changed || len(tc.files) != len(files) {
		tc.series, tc.runs = buildTrainingSeries(files)
	}
	tc.files = files
	s.Runs = tc.runs
	return s
}

func configuredTraining(c Config) []TrainingConfig {
	if c.Training == nil && c.TensorboardRoot != "" {
		return []TrainingConfig{{Type: "tensorboard", Name: "tensorboard", Root: c.TensorboardRoot}}
	}
	return c.Training
}

func trainingLoop(ctx context.Context, c Config, cache *Cache) {
	collector := trainingCollector{}
	sources := configuredTraining(c)
	periodic(ctx, time.Duration(c.MetadataSeconds)*time.Second, func() {
		s := collector.sample(ctx, sources, time.Now())
		if ctx.Err() == nil {
			cache.publishTraining(s, collector.series)
		}
	})
}
