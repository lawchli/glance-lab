package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func testWireVarint(data []byte, field, value uint64) []byte {
	data = binary.AppendUvarint(data, field<<3)
	return binary.AppendUvarint(data, value)
}

func testWireBytes(data []byte, field uint64, value []byte) []byte {
	data = binary.AppendUvarint(data, field<<3|2)
	data = binary.AppendUvarint(data, uint64(len(value)))
	return append(data, value...)
}

func testTFRecord(data []byte) []byte {
	crc := func(b []byte) uint32 {
		v := crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli))
		return (v>>15 | v<<17) + 0xa282ead8
	}
	record := binary.LittleEndian.AppendUint64(nil, uint64(len(data)))
	record = binary.LittleEndian.AppendUint32(record, crc(record))
	record = append(record, data...)
	return binary.LittleEndian.AppendUint32(record, crc(data))
}

func TestTensorboardSample(t *testing.T) {
	tc := trainingCollector{}
	s := tc.sample(context.Background(), []TrainingConfig{{"tensorboard", "tb", "samples/training/tensorboard"}}, time.Now())
	if !s.Available || s.Stale || len(s.Runs) != 1 || s.Runs[0].Run != "demo_run" || s.Runs[0].LastStep < 100 {
		t.Fatal(s)
	}
	points := tc.series[trainingSeriesKey{"tb", "demo_run", "eval/psnr"}]
	if len(points) != 1 || points[0].Step != 7000 || math.Abs(points[0].Value-22.574417) > 1e-6 || points[0].Time < 1e9 {
		t.Fatal(points)
	}
	train := tc.series[trainingSeriesKey{"tb", "demo_run", "train/loss"}]
	if len(train) != 35 || train[len(train)-1].Step != 7000 {
		t.Fatal(train)
	}
}

func TestTF2TensorScalarEncodings(t *testing.T) {
	f32 := binary.LittleEndian.AppendUint32(nil, math.Float32bits(-1.75))
	f64 := binary.LittleEndian.AppendUint64(nil, math.Float64bits(18.25))
	cases := []struct {
		name  string
		field []byte
		want  float64
		valid bool
	}{
		{"packed float", testWireBytes(testWireVarint(nil, 1, 1), 5, f32), -1.75, true},
		{"float tensor_content", testWireBytes(testWireVarint(nil, 1, 1), 4, f32), -1.75, true},
		{"unpacked double", append([]byte{8, 2, 49}, f64...), 18.25, true},
		{"packed int64", testWireBytes(testWireVarint(nil, 1, 9), 10, binary.AppendUvarint(nil, ^uint64(2))), -3, true},
		{"half", testWireVarint(testWireVarint(nil, 1, 19), 13, 0x3800), 0.5, true},
		{"rank one", testWireBytes(testWireBytes(testWireVarint(nil, 1, 1), 2, []byte{0x12, 2, 8, 1}), 5, f32), 0, false},
		{"unknown rank", testWireBytes(testWireBytes(testWireVarint(nil, 1, 1), 2, []byte{0x18, 1}), 5, f32), 0, false},
		{"not scalar content", testWireBytes(testWireVarint(nil, 1, 1), 4, f64), 0, false},
		{"malformed protobuf", []byte{8, 1, 42, 255}, 0, false},
	}
	for _, c := range cases {
		if got, ok := tensorScalar(c.field); ok != c.valid || (ok && got != c.want) {
			t.Errorf("%s: got %g, %t", c.name, got, ok)
		}
	}
}

func TestTFRecordPartialAppendAndChecksum(t *testing.T) {
	value := testWireBytes(nil, 1, []byte("val/zero"))
	value = testWireBytes(value, 8, testWireBytes(testWireVarint(nil, 1, 1), 5, make([]byte, 4)))
	summary := testWireBytes(nil, 1, value)
	makeEvent := func(step uint64) []byte {
		event := binary.LittleEndian.AppendUint64([]byte{9}, math.Float64bits(1700000000.25))
		event = testWireVarint(event, 2, step)
		return testTFRecord(testWireBytes(event, 5, summary))
	}
	first, second := makeEvent(3), makeEvent(4)
	path := filepath.Join(t.TempDir(), "events.out.tfevents.test")
	writeTest(t, path, string(append(first, second[:len(second)-3]...)))
	tc := trainingCollector{}
	config := []TrainingConfig{{"tensorboard", "tb", filepath.Dir(path)}}
	key := trainingSeriesKey{"tb", ".", "val/zero"}
	s := tc.sample(context.Background(), config, time.Now())
	if got := tc.series[key]; s.Stale || !reflect.DeepEqual(got, []TrainingPoint{{3, 1700000000.25, 0}}) {
		t.Fatal(s, got)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(second[len(second)-3:]); err != nil {
		t.Fatal(err)
	}
	f.Close()
	s = tc.sample(context.Background(), config, time.Now())
	if got := tc.series[key]; s.Stale || len(got) != 2 || got[1].Step != 4 {
		t.Fatal(s, got)
	}
	next := makeEvent(7)
	next[len(next)-1] ^= 1
	if err := readTensorboard(context.Background(), bytes.NewReader(next), "", func(string, TrainingPoint) error {
		t.Fatal("bad checksum reached event parser")
		return nil
	}); err == nil {
		t.Fatal("bad CRC accepted")
	}
}
