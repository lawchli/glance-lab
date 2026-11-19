package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const wandbSampleRun = "wandb/offline-run-20261119_114727-btuhxuvj"

func TestWandbSampleRun(t *testing.T) {
	tc := trainingCollector{}
	s := tc.sample(context.Background(), []TrainingConfig{{"wandb", "wb", "samples/training/wandb"}}, time.Now())
	if !s.Available || s.Stale || len(s.Runs) != 1 {
		t.Fatalf("bad catalog: %+v", s)
	}
	run := s.Runs[0]
	if run.Run != wandbSampleRun || run.Label != "walk-small" || run.Type != "wandb" || run.LastStep != 40 {
		t.Fatalf("bad run: %+v", run)
	}
	// Booleans, strings and the internal _step/_runtime/_timestamp keys are skipped.
	if !reflect.DeepEqual(run.Tags, []string{"eval.psnr", "train/loss"}) {
		t.Fatalf("bad tags: %v", run.Tags)
	}
	points := tc.series[trainingSeriesKey{"wb", wandbSampleRun, "train/loss"}]
	if len(points) != 5 || points[0].Step != 0 || points[0].Value != 1 || points[4].Step != 40 || points[4].Value != 1.0/41 {
		t.Fatalf("bad points: %+v", points)
	}
	if points[0].Time < 1.7e9 {
		t.Fatalf("missing _timestamp: %+v", points[0])
	}
	psnr := tc.series[trainingSeriesKey{"wb", wandbSampleRun, "eval.psnr"}]
	if len(psnr) != 5 || psnr[2].Value != 22 {
		t.Fatalf("bad nested key: %+v", psnr)
	}
}

// wandbChunk frames data as a single LevelDB log chunk.
func wandbChunk(kind byte, data []byte) []byte {
	var h [7]byte
	binary.LittleEndian.PutUint32(h[:4], crc32.Update(crc32.ChecksumIEEE([]byte{kind}), crc32.IEEETable, data))
	binary.LittleEndian.PutUint16(h[4:6], uint16(len(data)))
	h[6] = kind
	return append(h[:], data...)
}

func protoBytes(num int, b []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(num)<<3|2)
	out = binary.AppendUvarint(out, uint64(len(b)))
	return append(out, b...)
}

func TestWandbFramingAndTornTail(t *testing.T) {
	item := func(key, value string) []byte {
		return protoBytes(1, append(protoBytes(1, []byte(key)), protoBytes(16, []byte(value))...))
	}
	history := func(step string, loss string) []byte {
		return protoBytes(2, append(append(item("_step", step), item("loss", loss)...), item("_timestamp", "1795000000.5")...))
	}
	var file bytes.Buffer
	file.WriteString(":W&B\xe1\xbe\x00")
	file.Write(wandbChunk(1, history("1", "0.5")))
	// One record split across FIRST/MIDDLE/LAST chunks.
	rec := history("2", "0.25")
	file.Write(wandbChunk(2, rec[:3]))
	file.Write(wandbChunk(3, rec[3:7]))
	file.Write(wandbChunk(4, rec[7:]))
	// A large record that crosses a block boundary, padded per the format.
	big := protoBytes(2, append(item("_step", "3"), protoBytes(1, append(protoBytes(1, []byte("blob")), protoBytes(16, []byte(`"`+strings.Repeat("x", 40000)+`"`))...))...))
	first := 32768 - file.Len() - 7
	file.Write(wandbChunk(2, big[:first]))
	file.Write(wandbChunk(4, big[first:]))
	file.Write(wandbChunk(1, history("4", "0.125")))
	complete := file.Len()
	// A torn chunk at the end must not fail the parse.
	torn := wandbChunk(1, history("5", "0.0625"))
	file.Write(torn[:len(torn)-3])

	var got []TrainingPoint
	err := readWandb(context.Background(), bytes.NewReader(file.Bytes()), "", func(tag string, p TrainingPoint) error {
		if tag != "loss" {
			t.Fatalf("unexpected tag %q", tag)
		}
		got = append(got, p)
		return nil
	})
	want := []TrainingPoint{{1, 1795000000.5, 0.5}, {2, 1795000000.5, 0.25}, {4, 1795000000.5, 0.125}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v (complete %d bytes)", got, err, complete)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.wandb"), []byte("not wandb"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(filepath.Join(dir, "bad.wandb"))
	defer f.Close()
	if err := readWandb(context.Background(), f, "", func(string, TrainingPoint) error { return nil }); err != errWandbHeader {
		t.Fatalf("want header error, got %v", err)
	}
}
