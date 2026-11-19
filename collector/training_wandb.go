package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"strconv"
	"strings"
)

// Weights & Biases keeps every run, online or offline, in a local
// `run-<id>.wandb` file: a 7-byte ":W&B" header, then LevelDB log framing
// (32 KiB blocks, 7-byte chunk headers, FULL/FIRST/MIDDLE/LAST chunks) around
// wandb_internal.Record protobufs. Only history rows are read here.
//
// Field numbers come from wandb/proto/wandb_internal.proto:
//   Record:        history = 2, run = 17
//   HistoryRecord: item = 1, step = 2 (HistoryStep.num = 1)
//   HistoryItem:   key = 1, nested_key = 2, integer = 5 (sint64),
//                  number = 6 (double), value_json = 16
//   RunRecord:     display_name = 8

const (
	wandbBlockSize  = 32 << 10
	wandbHeaderSize = 7
	wandbMaxRecord  = 8 << 20
)

var errWandbHeader = errors.New("not a W&B datastore file")

type wandbLabelKey struct{}

// withTrainingLabel lets a parser report a human run name (W&B display_name).
func withTrainingLabel(ctx context.Context, set func(string)) context.Context {
	return context.WithValue(ctx, wandbLabelKey{}, set)
}

func setTrainingLabel(ctx context.Context, label string) {
	if set, ok := ctx.Value(wandbLabelKey{}).(func(string)); ok && label != "" {
		set(label)
	}
}

func readWandb(ctx context.Context, input io.Reader, _ string, emit trainingEmitter) error {
	reader := bufio.NewReaderSize(input, 64<<10)
	var header [wandbHeaderSize]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		if incompleteRecord(err) {
			return nil
		}
		return err
	}
	if string(header[:4]) != ":W&B" {
		return errWandbHeader
	}
	offset := wandbHeaderSize // position inside the current 32 KiB block
	var record []byte
	var chunk [wandbHeaderSize]byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if left := wandbBlockSize - offset; left < wandbHeaderSize {
			if _, err := reader.Discard(left); err != nil {
				return nil
			}
			offset = 0
		}
		if _, err := io.ReadFull(reader, chunk[:]); err != nil {
			return nil // end of file or a chunk still being written
		}
		offset += wandbHeaderSize
		checksum := binary.LittleEndian.Uint32(chunk[:4])
		length := int(binary.LittleEndian.Uint16(chunk[4:6]))
		kind := chunk[6]
		if kind == 0 && length == 0 && checksum == 0 {
			// Zero padding up to the end of the block.
			if _, err := reader.Discard(wandbBlockSize - offset); err != nil {
				return nil
			}
			offset = 0
			continue
		}
		if length > wandbBlockSize-offset {
			return nil
		}
		data := make([]byte, length)
		if _, err := io.ReadFull(reader, data); err != nil {
			return nil
		}
		offset += length
		crc := crc32.Update(crc32.ChecksumIEEE([]byte{kind}), crc32.IEEETable, data)
		if crc != checksum {
			return nil // torn write at the tail; retried when the file changes
		}
		switch kind {
		case 1: // FULL
			record = data
		case 2: // FIRST
			record = append(record[:0:0], data...)
			continue
		case 3: // MIDDLE
			if record == nil || len(record)+len(data) > wandbMaxRecord {
				record = nil
				continue
			}
			record = append(record, data...)
			continue
		case 4: // LAST
			if record == nil {
				continue
			}
			record = append(record, data...)
		default:
			return errors.New("invalid W&B chunk type")
		}
		if err := wandbRecord(ctx, record, emit); err != nil {
			return err
		}
		record = nil
	}
}

type protoField struct {
	num  uint64
	wire uint64
	v    uint64 // varint or fixed value
	b    []byte // length-delimited payload
}

// nextField decodes one protobuf field from buf and returns the rest.
func nextField(buf []byte) (protoField, []byte, bool) {
	key, n := binary.Uvarint(buf)
	if n <= 0 {
		return protoField{}, nil, false
	}
	buf = buf[n:]
	f := protoField{num: key >> 3, wire: key & 7}
	switch f.wire {
	case 0:
		v, n := binary.Uvarint(buf)
		if n <= 0 {
			return f, nil, false
		}
		f.v, buf = v, buf[n:]
	case 1:
		if len(buf) < 8 {
			return f, nil, false
		}
		f.v, buf = binary.LittleEndian.Uint64(buf), buf[8:]
	case 2:
		l, n := binary.Uvarint(buf)
		if n <= 0 || l > uint64(len(buf)-n) {
			return f, nil, false
		}
		f.b, buf = buf[n:n+int(l)], buf[n+int(l):]
	case 5:
		if len(buf) < 4 {
			return f, nil, false
		}
		f.v, buf = uint64(binary.LittleEndian.Uint32(buf)), buf[4:]
	default:
		return f, nil, false
	}
	return f, buf, true
}

func wandbRecord(ctx context.Context, rec []byte, emit trainingEmitter) error {
	for len(rec) > 0 {
		f, rest, ok := nextField(rec)
		if !ok {
			return nil
		}
		rec = rest
		switch {
		case f.num == 2 && f.wire == 2:
			return wandbHistory(f.b, emit)
		case f.num == 17 && f.wire == 2:
			wandbRun(ctx, f.b)
		}
	}
	return nil
}

func wandbRun(ctx context.Context, run []byte) {
	for len(run) > 0 {
		f, rest, ok := nextField(run)
		if !ok {
			return
		}
		run = rest
		if f.num == 8 && f.wire == 2 {
			setTrainingLabel(ctx, strings.TrimSpace(string(f.b)))
		}
	}
}

type wandbValue struct {
	tag   string
	value float64
}

func wandbHistory(hist []byte, emit trainingEmitter) error {
	var values []wandbValue
	step, haveStep := int64(0), false
	stepItem, haveStepItem := int64(0), false
	timestamp := 0.0
	for len(hist) > 0 {
		f, rest, ok := nextField(hist)
		if !ok {
			break
		}
		hist = rest
		switch {
		case f.num == 1 && f.wire == 2:
			tag, value, ok := wandbItem(f.b)
			if !ok {
				continue
			}
			switch tag {
			case "_step":
				stepItem, haveStepItem = int64(value), true
			case "_timestamp":
				timestamp = value
			default:
				if !strings.HasPrefix(tag, "_") {
					values = append(values, wandbValue{tag, value})
				}
			}
		case f.num == 2 && f.wire == 2:
			for b := f.b; len(b) > 0; {
				sf, rest, ok := nextField(b)
				if !ok {
					break
				}
				b = rest
				if sf.num == 1 && sf.wire == 0 {
					step, haveStep = int64(sf.v), true
				}
			}
		}
	}
	if !haveStep || (step == 0 && haveStepItem) {
		step = stepItem
	}
	for _, v := range values {
		if err := emit(v.tag, TrainingPoint{Step: step, Time: timestamp, Value: v.value}); err != nil {
			return err
		}
	}
	return nil
}

// wandbItem returns the joined key and the numeric value of one HistoryItem.
// Strings, booleans, media, histograms and other JSON objects are skipped.
func wandbItem(item []byte) (string, float64, bool) {
	var key string
	var nested []string
	value, have := 0.0, false
	for len(item) > 0 {
		f, rest, ok := nextField(item)
		if !ok {
			return "", 0, false
		}
		item = rest
		switch {
		case f.num == 1 && f.wire == 2:
			key = string(f.b)
		case f.num == 2 && f.wire == 2:
			nested = append(nested, string(f.b))
		case f.num == 5 && f.wire == 0:
			value, have = float64(int64(f.v>>1)^-int64(f.v&1)), true
		case f.num == 6 && f.wire == 1:
			value, have = math.Float64frombits(f.v), true
		case f.num == 16 && f.wire == 2:
			// Numbers only: strings, booleans, media and histograms are JSON
			// strings or objects and fail to parse here.
			if v, err := strconv.ParseFloat(string(f.b), 64); err == nil {
				value, have = v, true
			}
		}
	}
	if key == "" {
		key = strings.Join(nested, ".")
	}
	return key, value, have && key != ""
}
