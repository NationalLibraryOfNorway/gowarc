// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWriterPositions(t *testing.T) {
	for _, compression := range []Compression{Plain, Gzip} {
		t.Run(fmt.Sprint(compression), func(t *testing.T) {
			dst := bytes.NewBufferString("prefix")
			w, err := NewWriter(dst, WriterConfig{Compression: compression, Offset: 6})
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				start := dst.Len()
				r := createTestRecord()
				result, err := w.Write(r)
				checkClose(t, r)
				if err != nil {
					t.Fatal(err)
				}
				want := Position{Offset: int64(start), Size: int64(dst.Len() - start), Space: Physical}
				if result.Position != want || result.FileName != "" {
					t.Fatalf("got %+v want %+v", result, want)
				}
				rd, err := NewReader(bytes.NewReader(dst.Bytes()), ReaderConfig{Offset: want.Offset})
				if err != nil {
					t.Fatal(err)
				}
				rec, err := rd.Next()
				if err != nil || rec.Position != want {
					t.Fatalf("reopen: %+v %v", rec, err)
				}
				if n, err := WriteRecord(io.Discard, rec.WarcRecord); err != nil || n != uncompressedRecordSize {
					t.Fatalf("serialized size: %d, %v", n, err)
				}
				checkClose(t, rec)
				if _, err := rd.Next(); err != io.EOF {
					t.Fatal(err)
				}
				checkClose(t, rd)
			}
			checkClose(t, w)
			checkClose(t, w)
			if _, err := w.Write(nil); !errors.Is(err, os.ErrClosed) {
				t.Fatal(err)
			}
		})
	}
}

func TestWriterRejectsInvalidInput(t *testing.T) {
	level := 10
	for _, cfg := range []WriterConfig{{Offset: -1}, {Compression: 99}, {Level: &level}} {
		if _, err := NewWriter(io.Discard, cfg); err == nil {
			t.Fatal(cfg)
		}
	}
	for _, opt := range []FileWriterOption{WithCompressionLevel(-2), WithExpectedCompressionRatio(2), WithMaxFileSize(-1), WithOpenFileSuffix(""), WithFileNameGenerator(nil)} {
		if _, err := NewFileWriter(opt); err == nil {
			t.Fatal("accepted invalid option")
		}
	}
	if _, err := NewWriterPool(0); err == nil {
		t.Fatal("accepted empty pool")
	}
	var dst bytes.Buffer
	w, err := NewWriter(&dst, WriterConfig{Compression: Gzip})
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, w)
	rd, err := NewReader(strings.NewReader(strings.TrimSuffix(framingRecord(), "ck\r\n\r\n")), ReaderConfig{}, WithPartialRecords())
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, rd)
	partial, err := rd.Next()
	if partial.WarcRecord == nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	defer checkClose(t, partial)
	if _, err := WriteRecord(&dst, partial.WarcRecord); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if _, err := w.Write(partial.WarcRecord); !errors.Is(err, io.ErrUnexpectedEOF) || dst.Len() != 0 {
		t.Fatalf("partial: %v len %d", err, dst.Len())
	}
	r := createTestRecord()
	defer checkClose(t, r)
	if _, err := w.Write(r); err != nil {
		t.Fatal(err)
	}
}

// Deliberately break the io.Writer contract at a particular byte.
type shortDestination struct{ left int }

func (d *shortDestination) Write(p []byte) (int, error) {
	n := min(d.left, len(p))
	d.left -= n
	return n, nil
}

func TestWriterShortWrites(t *testing.T) {
	r := createTestRecord()
	defer checkClose(t, r)
	for _, limit := range []int{2, 11, 40, 565} {
		if n, err := WriteRecord(&shortDestination{limit}, r); n != int64(limit) || !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("limit %d: %d %v", limit, n, err)
		}
	}
	for _, compression := range []Compression{Plain, Gzip} {
		var dst bytes.Buffer
		good, err := NewWriter(&dst, WriterConfig{Compression: compression})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := good.Write(r); err != nil {
			t.Fatal(err)
		}
		checkClose(t, good)
		// Fail in the last byte, including the gzip trailer.
		w, err := NewWriter(&shortDestination{dst.Len() - 1}, WriterConfig{Compression: compression})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if result, err := w.Write(r); !errors.Is(err, io.ErrShortWrite) || result != (WriteResult{}) {
				t.Fatalf("got %+v %v", result, err)
			}
		}
		if err := w.Close(); !errors.Is(err, io.ErrShortWrite) {
			t.Fatal(err)
		}
	}
}

func TestFileWriterBatchReferences(t *testing.T) {
	dir := t.TempDir()
	w := testFileWriter(t, WithFileNameGenerator(&PatternNameGenerator{Directory: dir}), WithAddWarcConcurrentToHeader(true), WithWarcInfoFunc(func(b WarcRecordBuilder) error { _, err := b.WriteString("software: test\r\n"); return err }))
	a, b := createTestRecord(), createTestRecord()
	defer checkClose(t, a)
	defer checkClose(t, b)
	b.WarcHeader().Set(WarcRecordID, "<urn:uuid:aaaaaaaa-0221-11e7-adb1-0242ac120008>")
	batch, err := w.WriteBatch(a, b)
	if err != nil || len(batch) != 2 {
		t.Fatalf("%+v %v", batch, err)
	}
	checkClose(t, w)
	rd, err := Open(filepath.Join(dir, batch[0].FileName), ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, rd)
	info, err := rd.Next()
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, info)
	for i, src := range []WarcRecord{a, b} {
		if src.WarcHeader().Has(WarcWarcinfoID) || src.WarcHeader().Has(WarcConcurrentTo) {
			t.Fatal("changed caller headers")
		}
		if _, err := WriteRecord(io.Discard, src); err != nil {
			t.Fatal(err)
		}
		rec, err := rd.Next()
		if err != nil {
			t.Fatal(err)
		}
		defer checkClose(t, rec)
		h := rec.WarcRecord.WarcHeader()
		links := h.GetAll(WarcConcurrentTo)
		if rec.Position != batch[i].Position || h.Get(WarcWarcinfoID) != info.WarcRecord.WarcHeader().Get(WarcRecordID) || len(links) != 1 || links[0] != []WarcRecord{b, a}[i].WarcHeader().Get(WarcRecordID) {
			t.Fatalf("record %d: %+v %v", i, rec.Position, h)
		}
	}
}

type failingRecord struct {
	WarcRecord
	err error
}

func (r failingRecord) Block() Block { return failingBlock{r.WarcRecord.Block(), r.err} }

type failingBlock struct {
	Block
	err error
}

func (b failingBlock) RawBytes() (io.Reader, error) { return nil, b.err }

func TestFileWriterRetiresFailedFile(t *testing.T) {
	dir := t.TempDir()
	cause, hookErr := errors.New("source failure"), errors.New("hook failure")
	var failed, published string
	w := testFileWriter(t, WithFileNameGenerator(&PatternNameGenerator{Directory: dir}),
		WithFailedFileHook(func(path string, err error) error {
			if !errors.Is(err, cause) {
				t.Fatal(err)
			}
			failed = path
			return hookErr
		}), WithAfterFileCreationHook(func(name string, _ int64, _ string) error { published = name; return nil }))
	r := createTestRecord()
	defer checkClose(t, r)
	prefix, err := w.WriteBatch(r, failingRecord{r, cause}, r)
	if !errors.Is(err, cause) || !errors.Is(err, hookErr) || len(prefix) != 1 || published != "" {
		t.Fatalf("prefix %v error %v published %s", prefix, err, published)
	}
	if failed != filepath.Join(dir, prefix[0].FileName+".open") {
		t.Fatal(failed)
	}
	before, err := os.ReadFile(failed)
	if err != nil || int64(len(before)) <= prefix[0].Position.Size {
		t.Fatalf("missing partial bytes: %v", err)
	}
	next, err := w.Write(r)
	if err != nil || next.Position.Offset != 0 || next.FileName == prefix[0].FileName {
		t.Fatalf("next %+v %v", next, err)
	}
	checkClose(t, w)
	after, err := os.ReadFile(failed)
	if err != nil || !bytes.Equal(before, after) || published != filepath.Join(dir, next.FileName) {
		t.Fatalf("failed %s published %s: %v", failed, published, err)
	}
}

func TestFileWriterFinalization(t *testing.T) {
	for _, stage := range []string{"before", "sync", "close", "rename", "after"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			failure := errors.New(stage)
			var failed, published bool
			w := testFileWriter(t, WithFileNameGenerator(&PatternNameGenerator{Directory: dir}), WithFlush(true),
				WithBeforeFileCreationHook(func(string) error {
					if stage == "before" {
						return failure
					}
					return nil
				}),
				WithAfterFileCreationHook(func(string, int64, string) error { published = true; return failure }),
				WithFailedFileHook(func(string, error) error { failed = true; return nil }))
			r := createTestRecord()
			defer checkClose(t, r)
			result, err := w.Write(r)
			if stage == "before" {
				if !errors.Is(err, failure) || w.file != nil || failed {
					t.Fatal(err)
				}
				checkClose(t, w)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			final := filepath.Join(dir, result.FileName)
			switch stage {
			case "sync":
				// Let serialization succeed, but force Sync on a closed descriptor.
				w.stream.out.dst = io.Discard
				checkClose(t, w.file)
				if result, err := w.Write(r); err == nil || !failed || published || result != (WriteResult{}) {
					t.Fatalf("sync: %+v %v", result, err)
				}
				checkClose(t, w)
				return
			case "close":
				checkClose(t, w.file)
			case "rename":
				if err := os.Mkdir(final, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				err = w.Close()
				if err == nil {
					t.Fatal("missing finalization error")
				}
				if stage == "after" {
					if !published || failed || !errors.Is(err, failure) {
						t.Fatal(err)
					}
					if _, err := os.Stat(final); err != nil {
						t.Fatal(err)
					}
				} else {
					if published || !failed {
						t.Fatal(err)
					}
					if _, err := os.Stat(final + ".open"); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestWriterPoolShutdown(t *testing.T) {
	var started sync.Once
	entered, release := make(chan struct{}), make(chan struct{})
	p, err := NewWriterPool(2, WithFileNameGenerator(&PatternNameGenerator{Directory: t.TempDir()}), WithBeforeFileCreationHook(func(string) error { started.Do(func() { close(entered); <-release }); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	r := createTestRecord()
	defer checkClose(t, r)
	done := make(chan error, 1)
	go func() { _, err := p.WriteBatch(r); done <- err }()
	<-entered
	rotated := make(chan error, 1)
	go func() { rotated <- p.Rotate() }()
	select {
	case err := <-rotated:
		t.Fatalf("rotation overtook pending write: %v", err)
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-rotated; err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			rec := createTestRecord()
			defer checkClose(t, rec)
			if _, err := p.Write(rec); err != nil && !errors.Is(err, os.ErrClosed) {
				t.Error(err)
			}
		})
	}
	checkClose(t, p)
	wg.Wait()
	if err := p.Rotate(); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := p.Write(r); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func BenchmarkWriterPool(b *testing.B) {
	for _, count := range []int{1, 4} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			p, err := NewWriterPool(count, WithFileNameGenerator(&PatternNameGenerator{Directory: b.TempDir()}))
			if err != nil {
				b.Fatal(err)
			}
			defer checkClose(b, p)
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				r := createTestRecord()
				defer checkClose(b, r)
				for pb.Next() {
					if _, err := p.Write(r); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

func TestFileWriterPublicationCollision(t *testing.T) {
	dir := t.TempDir()
	var failed string
	var published bool
	w := testFileWriter(t, WithFileNameGenerator(&PatternNameGenerator{Directory: dir}),
		WithFailedFileHook(func(path string, cause error) error {
			failed = path
			return nil
		}),
		WithAfterFileCreationHook(func(string, int64, string) error {
			published = true
			return nil
		}))
	r := createTestRecord()
	defer checkClose(t, r)
	result, err := w.Write(r)
	if err != nil {
		t.Fatal(err)
	}
	// Another producer publishes the final path after the .open file exists.
	final := filepath.Join(dir, result.FileName)
	if err := os.WriteFile(final, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); !errors.Is(err, os.ErrExist) || published || failed != final+".open" {
		t.Fatalf("close: %v, published %v, failed path %q", err, published, failed)
	}
	if data, err := os.ReadFile(final); err != nil || string(data) != "original" {
		t.Fatalf("original archive changed: %v", err)
	}
	if info, err := os.Stat(failed); err != nil || info.Size() != result.Position.Size {
		t.Fatalf("missing or incomplete retained file: %v", err)
	}
}
