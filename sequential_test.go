// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bufio"
	"bytes"
	stdgzip "compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/klauspost/compress/gzip"
)

// Compress each argument independently of gowarc's writer and gzip implementation.
func gzipMembers(t *testing.T, members ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, member := range members {
		w := stdgzip.NewWriter(&buf)
		if _, err := io.WriteString(w, member); err != nil {
			t.Fatal(err)
		}
		checkClose(t, w)
	}
	return buf.Bytes()
}

func TestGzipMemberTrailingData(t *testing.T) {
	wire := framingRecord()
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		opts []WarcRecordOption
	}{
		{"default", nil},
		{"header", []WarcRecordOption{WithHeaderOnly()}},
		{"strict", []WarcRecordOption{WithStrictValidation()}},
		{"disabled", []WarcRecordOption{WithNoValidation()}},
		{"recovery", []WarcRecordOption{WithRecordRecovery(), WithPartialRecords(), WithRawBlockFallback(), WithBufferMaxMemBytes(1), WithBufferTmpDir(dir)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tail := range []string{wire, "\r\n" + wire, strings.Repeat("\n", 65536) + wire, "WAR", "!"} {
				input := bufio.NewReader(bytes.NewReader(gzipMembers(t, wire+tail)))
				rec, _, _, err := testDecoder(tc.opts...).read(input)
				var frame *RecordFramingError
				var incomplete *IncompleteRecordError
				if rec != nil || !errors.Is(err, ErrGzipMemberTrailingData) ||
					!errors.As(err, &frame) || frame.Stage != RecordBoundary || errors.As(err, &incomplete) {
					t.Fatalf("tail length %d: got record %v, error %v", len(tail), rec, err)
				}
			}
		})
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("temporary files after failure: %v, error %v", entries, err)
	}
}

func TestGzipMemberIteration(t *testing.T) {
	wire := framingRecord()
	first := gzipMembers(t, wire+"\r\n\n")
	data := append(first, gzipMembers(t, wire+wire, wire)...)
	r, err := NewReader(bytes.NewReader(data), ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, r)
	n := 0
	for rec, err := range r.Records() {
		checkClose(t, rec)
		switch n {
		case 0:
			if err != nil || rec.WarcRecord == nil || rec.Offset != 0 || rec.Size != int64(len(first)) {
				t.Fatalf("first member: %+v, %v", rec, err)
			}
		case 1:
			if !errors.Is(err, ErrGzipMemberTrailingData) || rec.WarcRecord != nil || rec.Offset != int64(len(first)) {
				t.Fatalf("shared member: %+v, %v", rec, err)
			}
		}
		n++
	}
	if n != 2 {
		t.Fatalf("got %d iterations, want one record and one failure", n)
	}

	data = gzipMembers(t, wire[:len(wire)-6], wire[len(wire)-6:])
	split, err := NewReader(bytes.NewReader(data), ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, split)
	if rec, err := split.Next(); rec.WarcRecord != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("split record: %+v, %v", rec, err)
	}
}

func TestSequentialGzipLayouts(t *testing.T) {
	a := framingRecord()
	body := strings.Repeat("data", 32768)
	b := headerOnlyWire("resource", "text/plain", fmt.Sprintf("Content-Length: %d\r\n", len(body)), body) + "\r\n\r\n"
	for name, members := range map[string][]string{
		"aligned": {a, b, a},
		"shared":  {a + b + a},
		"mixed":   {a, b + a},
		"split":   {a[:10], a[10:] + b[:512], b[512:] + a},
	} {
		for _, header := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/header=%v", name, header), func(t *testing.T) {
				var opts []WarcRecordOption
				if header {
					opts = append(opts, WithHeaderOnly())
				}
				r, err := NewReader(bytes.NewReader(gzipMembers(t, members...)), ReaderConfig{Mode: Sequential}, opts...)
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, r)
				var off int64
				for _, wire := range []string{a, b, a} {
					rec, err := r.Next()
					if err != nil || rec.WarcRecord == nil || rec.Space != Uncompressed || rec.Offset != off || rec.Size != int64(len(wire)) || (rec.WarcRecord.Block() == nil) != header {
						t.Fatalf("at %d: %+v, %v", off, rec, err)
					}
					checkClose(t, rec)
					off += int64(len(wire))
				}
				if _, err := r.Next(); err != io.EOF {
					t.Fatalf("expected EOF, got %v", err)
				}
			})
		}
	}
}

func TestSequentialGzipErrors(t *testing.T) {
	wire := framingRecord()
	data := gzipMembers(t, wire+wire)
	bad := bytes.Clone(data)
	bad[len(bad)-8] ^= 1
	for _, tc := range []struct {
		name  string
		input []byte
		want  error
	}{
		{"checksum", bad, gzip.ErrChecksum},
		{"truncated", data[:len(data)-1], io.ErrUnexpectedEOF},
		{"garbage", gzipMembers(t, wire+wire+"!"), ErrNoRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewReader(bytes.NewReader(tc.input), ReaderConfig{Mode: Sequential})
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, r)
			n := 0
			for rec, err := range r.Records() {
				checkClose(t, rec)
				if n < 2 && (err != nil || rec.WarcRecord == nil) || n == 2 && !errors.Is(err, tc.want) {
					t.Fatalf("iteration %d: %+v, %v", n, rec, err)
				}
				n++
			}
			if n != 3 {
				t.Fatalf("got %d iterations, want two records and an error", n)
			}
		})
	}
}

func TestSequentialGzipRecovery(t *testing.T) {
	wire := framingRecord()
	data := gzipMembers(t, "junk"+wire+wire[:len(wire)-5])
	r, err := NewReader(bytes.NewReader(data), ReaderConfig{Mode: Sequential}, WithRecordRecovery(), WithPartialRecords())
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, r)
	rec, err := r.Next()
	defer checkClose(t, rec)
	var gap *SkippedBytesError
	if err != nil || rec.Offset != 4 || len(rec.Validation) == 0 || !errors.As(rec.Validation[0], &gap) || gap.Count != 4 {
		t.Fatalf("recovered: %+v, %v", rec, err)
	}
	partial, err := r.Next()
	defer checkClose(t, partial)
	var incomplete *IncompleteRecordError
	if partial.WarcRecord == nil || !errors.As(err, &incomplete) || incomplete.Actual != 4 {
		t.Fatalf("partial: %+v, %v", partial, err)
	}
}

type gzipTestSource struct {
	*bytes.Reader
	closed bool
}

func (s *gzipTestSource) Close() error {
	s.closed = true
	return nil
}

func TestSequentialGzipOwnership(t *testing.T) {
	data := gzipMembers(t, framingRecord())
	src := &gzipTestSource{Reader: bytes.NewReader(data)}
	if _, err := NewReader(src, ReaderConfig{Mode: Sequential}, WithHeaderOnly(), WithPartialRecords()); err == nil || src.closed || src.Len() != len(data) {
		t.Fatalf("invalid options: %v, closed %v, remaining %d", err, src.closed, src.Len())
	}
	r, err := NewReader(src, ReaderConfig{Mode: Sequential})
	if err != nil {
		t.Fatal(err)
	}
	checkClose(t, r)
	if !src.closed {
		t.Fatal("source still open")
	}

	bad := &gzipTestSource{Reader: bytes.NewReader([]byte("\x1f\x8binvalid gzip header"))}
	var frame *RecordFramingError
	if _, err := NewReader(bad, ReaderConfig{Mode: Sequential}); !errors.As(err, &frame) || frame.Stage != GzipHeader || bad.closed {
		t.Fatalf("bad header: %v, closed %v", err, bad.closed)
	}
}

func TestReaderPositions(t *testing.T) {
	wire := framingRecord()
	member := gzipMembers(t, wire)
	for _, tc := range []struct {
		name  string
		mode  ReadMode
		data  []byte
		space OffsetSpace
		size  int
		count int
	}{
		{"plain", Sequential, []byte(wire), Physical, len(wire), 1},
		{"aligned", RecordAligned, member, Physical, len(member), 1},
		{"padded single", Sequential, append([]byte("\r\n"), member...), Uncompressed, len(wire), 1},
		{"padded shared", Sequential, append(bytes.Repeat([]byte("\n"), 8192), gzipMembers(t, wire+wire)...), Uncompressed, len(wire), 2},
		{"variable", Sequential, gzipMembers(t, wire+wire+wire, wire, wire+wire), Uncompressed, len(wire), 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewReader(bytes.NewReader(tc.data), ReaderConfig{Mode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, r)
			n := 0
			for rec, err := range r.Records() {
				checkClose(t, rec)
				want := Position{Offset: int64(n * tc.size), Size: int64(tc.size), Space: tc.space}
				if err != nil || rec.Position != want {
					t.Fatalf("record %d: %v %v, want %v", n, rec.Position, err, want)
				}
				off, size, ok := rec.PhysicalRange()
				if ok != (tc.space == Physical) || ok && (off != want.Offset || size != want.Size) {
					t.Fatalf("physical range: %d %d %v", off, size, ok)
				}
				n++
			}
			if n != tc.count {
				t.Fatalf("got %d records, want %d", n, tc.count)
			}
		})
	}
}

func TestSequentialRecoveryOnlyScansWARC(t *testing.T) {
	const junk = "!\x1f\x8bgarbage"
	data := gzipMembers(t, junk+framingRecord())
	r, err := NewReader(bytes.NewReader(data), ReaderConfig{Mode: Sequential}, WithRecordRecovery())
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, r)
	rec, err := r.Next()
	defer checkClose(t, rec)
	if err != nil || rec.Offset != int64(len(junk)) || rec.Space != Uncompressed || len(rec.Validation) == 0 {
		t.Fatalf("got %+v %v", rec, err)
	}
}

func TestSequentialRejectsOffsetBeforeRead(t *testing.T) {
	src := bytes.NewReader([]byte("abc"))
	if _, err := NewReader(src, ReaderConfig{Mode: Sequential, Offset: 1}); err == nil || src.Len() != 3 {
		t.Fatalf("error %v remaining %d", err, src.Len())
	}
}

func TestSequentialPlainPadding(t *testing.T) {
	const padding = "\r\n\n"
	r, err := NewReader(strings.NewReader(padding+framingRecord()), ReaderConfig{Mode: Sequential})
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, r)
	rec, err := r.Next()
	defer checkClose(t, rec)
	if err != nil || rec.Space != Physical || rec.Offset != int64(len(padding)) {
		t.Fatalf("position %+v, error %v", rec.Position, err)
	}
}
