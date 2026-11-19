package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

func metricLines(ctx context.Context, input io.Reader, visit func(string) error) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			if err := visit(line); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func metricTime(s string) float64 {
	if v, err := strconv.ParseFloat(s, 64); err == nil && isFinite(v) {
		return v
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return float64(t.Unix()) + float64(t.Nanosecond())/1e9
	}
	return 0
}

func readJSONMetrics(ctx context.Context, input io.Reader, _ string, emit trainingEmitter) error {
	return metricLines(ctx, input, func(line string) error {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &fields) != nil {
			return nil
		}
		step, err := strconv.ParseInt(string(fields["step"]), 10, 64)
		if err != nil {
			return nil
		}
		ts := strings.Trim(string(fields["time"]), "\"")
		point := TrainingPoint{Step: step, Time: metricTime(ts)}
		for tag, raw := range fields {
			if tag == "step" || tag == "time" {
				continue
			}
			if num, err := strconv.ParseFloat(string(raw), 64); err == nil {
				point.Value = num
				if err := emit(tag, point); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func readCSVMetrics(ctx context.Context, input io.Reader, _ string, emit trainingEmitter) error {
	var header []string
	stepColumn, timeColumn := -1, -1
	return metricLines(ctx, input, func(line string) error {
		row, err := csv.NewReader(strings.NewReader(line)).Read()
		if header == nil {
			if err != nil {
				return errors.New("invalid metrics CSV header")
			}
			seen := map[string]bool{}
			for i, field := range row {
				tag := strings.TrimSpace(strings.TrimPrefix(field, "\ufeff"))
				if tag == "" || seen[tag] {
					return errors.New("invalid metrics CSV column")
				}
				seen[tag] = true
				switch tag {
				case "step":
					stepColumn = i
				case "time":
					timeColumn = i
				}
				row[i] = tag
			}
			if stepColumn < 0 {
				return errors.New("metrics CSV requires a step column")
			}
			header = row
			return nil
		}
		if err != nil || len(row) != len(header) {
			return nil
		}
		step, err := strconv.ParseInt(strings.TrimSpace(row[stepColumn]), 10, 64)
		if err != nil {
			return nil
		}
		point := TrainingPoint{Step: step}
		if timeColumn >= 0 {
			point.Time = metricTime(strings.TrimSpace(row[timeColumn]))
		}
		for i, raw := range row {
			if i == stepColumn || i == timeColumn {
				continue
			}
			if num, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
				point.Value = num
				if err := emit(header[i], point); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func readMLflowMetrics(ctx context.Context, input io.Reader, tag string, emit trainingEmitter) error {
	return metricLines(ctx, input, func(line string) error {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil
		}
		millis, timeErr := strconv.ParseInt(fields[0], 10, 64)
		value, valueErr := strconv.ParseFloat(fields[1], 64)
		step, stepErr := strconv.ParseInt(fields[2], 10, 64)
		if timeErr != nil || valueErr != nil || stepErr != nil {
			return nil
		}
		return emit(tag, TrainingPoint{Step: step, Time: float64(millis) / 1000, Value: value})
	})
}
