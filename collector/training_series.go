package main

import (
	"math"
	"net/http"
	"strconv"
)

const (
	defaultSeriesPoints = 500
	maxSeriesPoints     = 5000
)

type TrainingSeries struct {
	Source     string          `json:"source"`
	Run        string          `json:"run"`
	Tag        string          `json:"tag"`
	PointCount int             `json:"point_count"`
	Points     []TrainingPoint `json:"points"`
}

func makeTrainingSeries(key trainingSeriesKey, points []TrainingPoint, limit int, smoothing float64) TrainingSeries {
	if smoothing > 0 && len(points) > 1 {
		smoothed := make([]TrainingPoint, len(points))
		smoothed[0] = points[0]
		for i := 1; i < len(points); i++ {
			smoothed[i] = points[i]
			v := smoothing*smoothed[i-1].Value + (1-smoothing)*points[i].Value
			if isFinite(v) {
				smoothed[i].Value = v
			}
		}
		points = smoothed
	}
	return TrainingSeries{Source: key.source, Run: key.run, Tag: key.tag, PointCount: len(points), Points: downsampleLTTB(points, limit)}
}

// LTTB selects the largest triangle against the average of the next bucket.
// Step and value are scaled for stable areas even for very large finite values.
func downsampleLTTB(points []TrainingPoint, limit int) []TrainingPoint {
	n := len(points)
	if n <= limit {
		return points
	}
	if limit == 1 {
		return points[n-1:]
	}
	if limit == 2 {
		return []TrainingPoint{points[0], points[n-1]}
	}
	out := make([]TrainingPoint, 0, limit)
	out = append(out, points[0])
	scale := 0.0
	for _, p := range points {
		scale = max(scale, math.Abs(p.Value))
	}
	if scale == 0 {
		scale = 1
	}
	stepWidth := float64(uint64(points[n-1].Step) - uint64(points[0].Step))
	if stepWidth == 0 {
		stepWidth = 1
	}
	x := func(i int) float64 {
		return float64(uint64(points[i].Step)-uint64(points[0].Step)) / stepWidth
	}
	buckets := limit - 2
	a := 0
	for i := 0; i < buckets; i++ {
		start := 1 + i*(n-2)/buckets
		end := 1 + (i+1)*(n-2)/buckets
		avgEnd := min(n, 1+(i+2)*(n-2)/buckets)
		var avgX, avgY float64
		for j := end; j < avgEnd; j++ {
			avgX += x(j)
			avgY += points[j].Value / scale
		}
		count := float64(avgEnd - end)
		avgX, avgY = avgX/count, avgY/count
		ax, ay := x(a), points[a].Value/scale
		best, largest := start, -1.0
		for j := start; j < end; j++ {
			area := math.Abs((ax-avgX)*(points[j].Value/scale-ay) - (ax-x(j))*(avgY-ay))
			if area > largest {
				best, largest = j, area
			}
		}
		out = append(out, points[best])
		a = best
	}
	return append(out, points[n-1])
}

func addTrainingRoutes(mux *http.ServeMux, cache *Cache) {
	mux.HandleFunc("GET /api/training/runs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(cache.get("training"))
	})
	mux.HandleFunc("GET /api/training/series", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := trainingSeriesKey{q.Get("source"), q.Get("run"), q.Get("tag")}
		if key.source == "" || key.run == "" || key.tag == "" {
			writeJSON(w, http.StatusBadRequest, apiError{"source, run and tag are required"})
			return
		}
		limit := defaultSeriesPoints
		if raw := q.Get("max_points"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 {
				writeJSON(w, http.StatusBadRequest, apiError{"max_points must be a positive integer"})
				return
			}
			limit = min(n, maxSeriesPoints)
		}
		smoothing := 0.0
		if raw := q.Get("smooth"); raw != "" {
			weight, err := strconv.ParseFloat(raw, 64)
			if err != nil || !isFinite(weight) || weight < 0 || weight >= 1 {
				writeJSON(w, http.StatusBadRequest, apiError{"smooth must be in [0,1)"})
				return
			}
			smoothing = weight
		}
		cache.mu.RLock()
		points, found := cache.series[key]
		cache.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, apiError{"unknown training series"})
			return
		}
		writeJSON(w, http.StatusOK, makeTrainingSeries(key, points, limit, smoothing))
	})
}
