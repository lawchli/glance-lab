package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"math/bits"
)

var (
	tfrecordCRC     = crc32.MakeTable(crc32.Castagnoli)
	errInvalidProto = errors.New("invalid Event protobuf")
)

func maskRecordCRC(crc uint32) uint32 {
	return bits.RotateLeft32(crc, -15) + 0xa282ead8
}

func incompleteRecord(err error) bool {
	return err == io.EOF || err == io.ErrUnexpectedEOF
}

// Read the TFRecord framing and verify the masked CRC32C of both fields.
// A record still being appended is retried on the next file change.
func readTensorboard(ctx context.Context, input io.Reader, _ string, emit trainingEmitter) error {
	const maxEventSize = 8 << 20
	reader := bufio.NewReaderSize(input, 64<<10)
	var header [12]byte
	var checksum [4]byte
	var buffer []byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			if incompleteRecord(err) {
				return nil
			}
			return err
		}
		size := binary.LittleEndian.Uint64(header[:8])
		if size > math.MaxInt64 || maskRecordCRC(crc32.Checksum(header[:8], tfrecordCRC)) != binary.LittleEndian.Uint32(header[8:]) {
			return errors.New("invalid TFRecord header")
		}
		var record []byte
		var crc uint32
		if size <= maxEventSize {
			if uint64(cap(buffer)) < size {
				buffer = make([]byte, size)
			}
			record = buffer[:size]
			if _, err := io.ReadFull(reader, record); err != nil {
				if incompleteRecord(err) {
					return nil
				}
				return err
			}
			crc = crc32.Checksum(record, tfrecordCRC)
		} else {
			// Training files can include large graphs; verify and skip those
			// records while keeping peak allocations bounded.
			hash := crc32.New(tfrecordCRC)
			remaining := int64(size)
			for remaining > 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
				n, err := io.CopyN(hash, reader, min(remaining, 1<<20))
				if err != nil {
					if incompleteRecord(err) {
						return nil
					}
					return err
				}
				remaining -= n
			}
			crc = hash.Sum32()
		}
		if _, err := io.ReadFull(reader, checksum[:]); err != nil {
			if incompleteRecord(err) {
				return nil
			}
			return err
		}
		if maskRecordCRC(crc) != binary.LittleEndian.Uint32(checksum[:]) {
			return errors.New("invalid TFRecord checksum")
		}
		if record != nil {
			if err := parseTensorboardEvent(record, emit); err != nil {
				return err
			}
		}
	}
}

type wireField struct {
	number uint64
	wire   uint64
	value  uint64
	data   []byte
}

type wireReader struct {
	data  []byte
	field wireField
	err   error
}

func (p *wireReader) next() bool {
	if len(p.data) == 0 || p.err != nil {
		return false
	}
	key, n := binary.Uvarint(p.data)
	if n <= 0 || key>>3 == 0 || key>>3 >= 1<<29 {
		p.err = errInvalidProto
		return false
	}
	p.data = p.data[n:]
	f := wireField{number: key >> 3, wire: key & 7}
	switch f.wire {
	case 0:
		f.value, n = binary.Uvarint(p.data)
		if n > 0 {
			p.data = p.data[n:]
		}
	case 1, 5:
		n = 8
		if f.wire == 5 {
			n = 4
		}
		if len(p.data) < n {
			n = 0
			break
		}
		f.data, p.data = p.data[:n], p.data[n:]
		f.value, _ = scalarBits(f.data)
	case 2:
		var length uint64
		length, n = binary.Uvarint(p.data)
		if n <= 0 || length > uint64(len(p.data)-n) {
			n = 0
			break
		}
		f.data, p.data = p.data[n:n+int(length)], p.data[n+int(length):]
	default:
		n = 0
	}
	if n <= 0 {
		p.err = errInvalidProto
		return false
	}
	p.field = f
	return true
}

func parseTensorboardEvent(data []byte, emit trainingEmitter) error {
	event := wireReader{data: data}
	var point TrainingPoint
	var summary []byte
	for event.next() {
		f := event.field
		switch {
		case f.number == 1 && f.wire == 1:
			point.Time = math.Float64frombits(f.value)
		case f.number == 2 && f.wire == 0:
			point.Step = int64(f.value)
		case f.number == 5 && f.wire == 2:
			summary = f.data
		}
	}
	if event.err != nil {
		return event.err
	}
	values := wireReader{data: summary}
	for values.next() {
		if values.field.number != 1 || values.field.wire != 2 {
			continue
		}
		value := wireReader{data: values.field.data}
		var tag []byte
		var ok bool
		for value.next() {
			f := value.field
			switch {
			case f.number == 1 && f.wire == 2:
				tag = f.data
			case f.number == 2 && f.wire == 5:
				point.Value, ok = float64(math.Float32frombits(uint32(f.value))), true
			case f.number == 8 && f.wire == 2:
				point.Value, ok = tensorScalar(f.data)
			}
		}
		if value.err != nil {
			return value.err
		}
		if ok && len(tag) > 0 && len(tag) <= maxTrainingTagBytes {
			if err := emit(string(tag), point); err != nil {
				return err
			}
		}
	}
	return values.err
}

// Fields, widths and dtypes are from TensorProto and DataType. Typed
// repeated values may be encoded as a single field or as a packed array.
type tensorEncoding struct {
	field, width, wire uint64
	decode             func(uint64) float64
}

var tensorEncodings = map[uint64]tensorEncoding{
	1: {5, 4, 5, func(v uint64) float64 { return float64(math.Float32frombits(uint32(v))) }},
	2: {6, 8, 1, math.Float64frombits},
	3: {7, 4, 0, func(v uint64) float64 { return float64(int32(v)) }},
	4: {7, 1, 0, func(v uint64) float64 { return float64(uint8(v)) }},
	5: {7, 2, 0, func(v uint64) float64 { return float64(int16(v)) }},
	6: {7, 1, 0, func(v uint64) float64 { return float64(int8(v)) }},
	9: {10, 8, 0, func(v uint64) float64 { return float64(int64(v)) }},
	10: {11, 1, 0, func(v uint64) float64 {
		if v != 0 {
			return 1
		}
		return 0
	}},
	14: {13, 2, 0, func(v uint64) float64 { return float64(math.Float32frombits(uint32(uint16(v)) << 16)) }},
	17: {7, 2, 0, func(v uint64) float64 { return float64(uint16(v)) }},
	19: {13, 2, 0, func(v uint64) float64 { return halfFloat(uint16(v)) }},
	22: {16, 4, 0, func(v uint64) float64 { return float64(uint32(v)) }},
	23: {17, 8, 0, func(v uint64) float64 { return float64(v) }},
}

func halfFloat(v uint16) float64 {
	exponent, fraction := (v>>10)&31, v&1023
	var value float64
	switch exponent {
	case 0:
		value = math.Ldexp(float64(fraction), -24)
	case 31:
		if fraction != 0 {
			return math.NaN()
		}
		value = math.Inf(1)
	default:
		value = math.Ldexp(float64(1024+fraction), int(exponent)-25)
	}
	if v&0x8000 != 0 {
		return -value
	}
	return value
}

func scalarBits(data []byte) (uint64, bool) {
	switch len(data) {
	case 1:
		return uint64(data[0]), true
	case 2:
		return uint64(binary.LittleEndian.Uint16(data)), true
	case 4:
		return uint64(binary.LittleEndian.Uint32(data)), true
	case 8:
		return binary.LittleEndian.Uint64(data), true
	default:
		return 0, false
	}
}

func tensorScalar(data []byte) (float64, bool) {
	p := wireReader{data: data}
	var dtype uint64
	var shape, content []byte
	for p.next() {
		f := p.field
		switch {
		case f.number == 1 && f.wire == 0:
			dtype = f.value
		case f.number == 2 && f.wire == 2:
			shape = f.data
		case f.number == 4 && f.wire == 2:
			content = f.data
		}
	}
	format, ok := tensorEncodings[dtype]
	if !ok || p.err != nil {
		return 0, false
	}
	s := wireReader{data: shape}
	for s.next() {
		if (s.field.number == 2 && s.field.wire == 2) || (s.field.number == 3 && s.field.wire == 0 && s.field.value != 0) {
			return 0, false
		}
	}
	if s.err != nil {
		return 0, false
	}
	if len(content) != 0 {
		raw, ok := scalarBits(content)
		return format.decode(raw), ok && uint64(len(content)) == format.width
	}
	p = wireReader{data: data}
	for p.next() {
		f := p.field
		if f.number != format.field {
			continue
		}
		if f.wire == format.wire {
			return format.decode(f.value), true
		}
		if f.wire == 2 && format.wire == 0 {
			raw, n := binary.Uvarint(f.data)
			return format.decode(raw), n > 0 && n == len(f.data)
		}
		if f.wire == 2 {
			raw, ok := scalarBits(f.data)
			return format.decode(raw), ok && uint64(len(f.data)) == format.width
		}
	}
	return 0, false
}
