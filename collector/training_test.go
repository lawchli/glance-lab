package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTrainingSourcesAndCache(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	logs, mlruns := t.TempDir(), t.TempDir()
	file := filepath.Join(logs, "run", "metrics.jsonl")
	writeTest(t, file, "{\"step\":2,\"time\":11.5,\"x\":4,\"y\":5}\ninvalid\n{\"step\":1,\"time\":10,\"x\":2,\"string\":\"ignored\"}\n")
	writeTest(t, filepath.Join(logs, "run", "metrics.csv"), "step,time,x,other\n2,12,3,9\n3,2026-11-19T00:00:01Z,NaN,11\nbad,row\n")
	writeTest(t, filepath.Join(logs, "csv", "metrics.csv"), "step,\"loss, smoothed\"\n-4,-0.5\n")
	writeTest(t, filepath.Join(mlruns, "0", "abcd", "metrics", "nested", "val"), "1700000000000 0.5 0\n1700000001100 3.25 2\n141 bad 3\n")
	writeTest(t, filepath.Join(mlruns, "0", "abcd", "params", "ignored"), "1700000001100 3.25 2\n")
	if err := os.Symlink(file, filepath.Join(logs, "metrics.jsonl")); err != nil {
		t.Fatal(err)
	}

	sources := []TrainingConfig{{"jsonl", "training", logs}, {"mlflow", "mlflow-store", mlruns}, {"tensorboard", "missing", filepath.Join(logs, "missing")}}
	tc := trainingCollector{}
	s := tc.sample(ctx, sources, now)
	if !s.Available || !s.Stale || len(s.Runs) != 3 || s.Sources[2].Available {
		t.Fatalf("bad catalog: %+v", s)
	}
	var run TrainingRun
	for _, candidate := range s.Runs {
		if candidate.Run == "run" {
			run = candidate
		}
	}
	if run.LastStep != 3 || run.UpdatedAt == 0 || !reflect.DeepEqual(run.Tags, []string{"other", "x", "y"}) {
		t.Fatal(run)
	}
	x := trainingSeriesKey{"training", "run", "x"}
	if got := tc.series[x]; !reflect.DeepEqual(got, []TrainingPoint{{1, 10, 2}, {2, 12, 3}}) {
		t.Fatal(got)
	}
	csv := trainingSeriesKey{"training", "csv", "loss, smoothed"}
	if got := tc.series[csv]; !reflect.DeepEqual(got, []TrainingPoint{{-4, 0, -0.5}}) {
		t.Fatal(got)
	}
	ml := trainingSeriesKey{"mlflow-store", "0/abcd", "nested/val"}
	if got := tc.series[ml]; !reflect.DeepEqual(got, []TrainingPoint{{0, 1700000000, 0.5}, {2, 1700000001.1, 3.25}}) {
		t.Fatal(got)
	}
	jsonKey := trainingFileKey{"training", "run/metrics.jsonl"}
	csvKey := trainingFileKey{"training", "run/metrics.csv"}
	cachedJSON, cachedCSV := tc.files[jsonKey], tc.files[csvKey]
	before := &tc.series[x][0]
	tc.sample(ctx, sources, now)
	if tc.files[jsonKey] != cachedJSON || tc.files[csvKey] != cachedCSV || &tc.series[x][0] != before {
		t.Fatal("unchanged files or series were rebuilt")
	}
	original, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(file), "next")
	writeTest(t, replacement, strings.Replace(string(body), `"x":2`, `"x":7`, 1))
	if err := os.Chtimes(replacement, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, file); err != nil {
		t.Fatal(err)
	}
	tc.sample(ctx, sources, now)
	if tc.files[jsonKey] == cachedJSON || tc.files[csvKey] != cachedCSV || tc.series[x][0].Value != 7 || before.Value != 2 {
		t.Fatal("same-size atomic replacement was missed or old snapshot mutated")
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"step":5,"time":16,"x":42}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	tc.sample(ctx, sources, now)
	if p := tc.series[x]; len(p) != 3 || p[2] != (TrainingPoint{5, 16, 42}) {
		t.Fatal(p)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	tc.sample(ctx, sources, now)
	if p := tc.series[x]; !reflect.DeepEqual(p, []TrainingPoint{{2, 12, 3}}) {
		t.Fatal("deleted file retained", p)
	}
}

func TestTrainingSeriesHTTP(t *testing.T) {
	key := trainingSeriesKey{"my source", "exp/run 1", "eval/x+z"}
	points := []TrainingPoint{{0, 0, 0}, {1, 1, 0}, {2, 2, 100}, {3, 3, 0}, {4, 4, 0}}
	cache := newCache()
	cache.publishTraining(TrainingSnapshot{Status: good(time.Now()), Runs: []TrainingRun{{Source: key.source, Run: key.run, Tags: []string{key.tag}}}}, map[trainingSeriesKey][]TrainingPoint{key: points})
	h := handler(cache, defaults())
	q := url.Values{"source": {key.source}, "run": {key.run}, "tag": {key.tag}}
	req := func(endpoint string, q url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", endpoint+"?"+q.Encode(), nil))
		return r
	}
	r := req("/api/training/runs", nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), key.run) {
		t.Fatal(r.Code, r.Body.String())
	}
	r = req("/api/all", nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"training":`) {
		t.Fatal(r.Code, r.Body.String())
	}
	q.Set("max_points", "3")
	r = req("/api/training/series", q)
	var series TrainingSeries
	if err := json.Unmarshal(r.Body.Bytes(), &series); err != nil || r.Code != 200 || series.PointCount != 5 ||
		!reflect.DeepEqual(series.Points, []TrainingPoint{points[0], points[2], points[4]}) {
		t.Fatal(r.Code, series, err)
	}
	q.Set("max_points", "1")
	q.Set("smooth", "0.5")
	r = req("/api/training/series", q)
	if err := json.Unmarshal(r.Body.Bytes(), &series); err != nil || r.Code != 200 || len(series.Points) != 1 || series.Points[0] != (TrainingPoint{4, 4, 12.5}) {
		t.Fatal(r.Code, series, err)
	}
	q.Set("smooth", "NaN")
	if r = req("/api/training/series", q); r.Code != 400 {
		t.Fatal(r.Code, r.Body.String())
	}
	q.Del("smooth")
	q.Set("tag", "other")
	if r = req("/api/training/series", q); r.Code != 404 {
		t.Fatal(r.Code, r.Body.String())
	}
}

func TestTrainingCLI(t *testing.T) {
	root := t.TempDir()
	writeTest(t, filepath.Join(root, "metrics.jsonl"), "{\"step\":1,\"val/loss\":4}\n{\"step\":3,\"val/loss\":-0.5}\n")
	var out, errOut bytes.Buffer
	if err := trainingCommand("tags", []string{"--dir", root, "--run", "."}, &out, &errOut); err != nil || out.String() != "val/loss\n" {
		t.Fatal(out.String(), errOut.String(), err)
	}
	out.Reset()
	if err := trainingCommand("plot", []string{"--dir", root, "--source", "jsonl", "--run", filepath.Base(root), "--tag", "val/loss", "--width", "40", "--height", "6"}, &out, &errOut); err != nil ||
		!strings.Contains(out.String(), "last -0.5 at step 3") || !strings.ContainsRune(out.String(), '└') {
		t.Fatal(out.String(), errOut.String(), err)
	}
	cache := newCache()
	tc := trainingCollector{}
	s := tc.sample(context.Background(), []TrainingConfig{{"jsonl", "space source", root}}, time.Now())
	cache.publishTraining(s, tc.series)
	server := httptest.NewServer(handler(cache, defaults()))
	defer server.Close()
	out.Reset()
	if err := trainingCommand("plot", []string{"--url", server.URL, "--source", "space source", "--run", ".", "--tag", "val/loss"}, &out, &errOut); err != nil ||
		!strings.Contains(out.String(), "last -0.5 at step 3") {
		t.Fatal(out.String(), errOut.String(), err)
	}
	single := renderTrainingPlot(TrainingSeries{Points: []TrainingPoint{{Step: 7, Value: 0}}}, 20, 4)
	if !strings.Contains(single, "last 0 at step 7") {
		t.Fatal(single)
	}
	extreme := renderTrainingPlot(TrainingSeries{Points: []TrainingPoint{{Step: math.MinInt64, Value: -math.MaxFloat64}, {Step: math.MaxInt64, Value: math.MaxFloat64}}}, 20, 4)
	if !strings.Contains(extreme, "at step 9223372036854775807") {
		t.Fatal(extreme)
	}
}
