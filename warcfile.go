/*
 * Copyright 2021 National Library of Norway.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gowarc

import (
	"errors"
	"fmt"

	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/nationallibraryofnorway/gowarc/v6/internal"
	"github.com/nationallibraryofnorway/gowarc/v6/internal/timestamp"
)

// WarcFileNameGenerator is the interface that wraps the NewWarcfileName function.
type WarcFileNameGenerator interface {
	// NewWarcfileName returns a directory (might be the empty string for current directory) and a file name
	NewWarcfileName() (string, string)
}

// PatternNameGenerator implements the WarcFileNameGenerator.
//
// New filenames are generated based on a pattern which defaults to the recommendation in the WARC 1.1 standard
// (https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1/#annex-c-informative-warc-file-size-and-name-recommendations).
// The pattern is like golangs fmt package (https://pkg.go.dev/fmt), but allows for named fields in curly braces.
// The available predefined names are:
//   - prefix   - content of the Prefix field
//   - ext      - content of the Extension field
//   - ts       - current time as 14-digit GMT Time-stamp
//   - serial   - atomically increased serial number for every generated file name. Initial value is 0 if Serial field is not set
//   - ip       - primary IP address of the node
//   - host     - host name of the node
//   - hostOrIp - host name of the node, falling back to IP address if host name could not be resolved
type PatternNameGenerator struct {
	Directory string         // Directory to store warcfiles. Defaults to the empty string
	Prefix    string         // Prefix available to be used in pattern. Defaults to the empty string
	Serial    int32          // Serial number available for use in pattern. It is atomically increased with every generated file name.
	Pattern   string         // Pattern for generated file name. Defaults to: "%{prefix}s%{ts}s-%04{serial}d-%{hostOrIp}s.%{ext}s"
	Extension string         // Extension for file name. Defaults to: "warc"
	Params    map[string]any // Parameters available to be used in pattern. If a custom parameter has the same key as a predefined field (prefix, ext, etc), the predefined field will take precedence
}

const (
	defaultPattern   = "%{prefix}s%{ts}s-%04{serial}d-%{hostOrIp}s.%{ext}s"
	defaultExtension = "warc"
)

// Allow overriding of time.Now for tests
var now = time.Now
var ip = internal.GetOutboundIP
var host = internal.GetHostName
var hostOrIp = internal.GetHostNameOrIP

// NewWarcfileName returns a directory (might be the empty string for current directory) and a file name
func (g *PatternNameGenerator) NewWarcfileName() (string, string) {
	pattern, ext := g.Pattern, g.Extension
	if pattern == "" {
		pattern = defaultPattern
	}
	if ext == "" {
		ext = defaultExtension
	}

	// Initialize parameter map with any custom parameters
	p := make(map[string]any)
	if g.Params != nil {
		for k, v := range g.Params {
			p[k] = v
		}
	}

	// Built-in parameters which take precedence over any custom parameters
	defaultParams := map[string]any{
		"ts":       timestamp.UTC14(now()),
		"serial":   atomic.AddInt32(&g.Serial, 1),
		"prefix":   g.Prefix,
		"ext":      ext,
		"ip":       ip(),
		"host":     host(),
		"hostOrIp": hostOrIp(),
	}

	// Add default parameters, overriding any custom parameters with the same key
	maps.Copy(p, defaultParams)

	name := internal.Sprintt(pattern, p)
	return g.Directory, name
}

// FileWriter serializes concurrent calls and owns at most one open file.
// Hooks run synchronously and must not call back into the writer.
type FileWriter struct {
	mu                   sync.Mutex
	opts                 *fileWriterOptions
	file                 *os.File
	stream               *Writer
	fileName, warcInfoID string
	closed               bool
	closeErr             error
}

func fileOptions(opts []FileWriterOption) (*fileWriterOptions, error) {
	o := defaultFileWriterOptions()
	for _, opt := range opts {
		opt.apply(&o)
	}
	switch {
	case o.nameGenerator == nil:
		return nil, errors.New("gowarc: missing filename generator")
	case o.openFileSuffix == "":
		return nil, errors.New("gowarc: an open file suffix is required to retain incomplete files")
	case o.maxFileSize < 0:
		return nil, errors.New("gowarc: negative maximum file size")
	case !(o.expectedCompressionRatio > 0 && o.expectedCompressionRatio <= 1):
		return nil, errors.New("gowarc: expected compression ratio must be in (0,1]")
	}
	return &o, o.config().validate()
}

func (o *fileWriterOptions) config() WriterConfig {
	cfg := WriterConfig{Level: &o.gzipLevel}
	if o.compress {
		cfg.Compression = Gzip
	}
	return cfg
}

// NewFileWriter creates files lazily. Defaults include gzip, a .open
// suffix during writing and a 1 GiB rotation target.
func NewFileWriter(opts ...FileWriterOption) (*FileWriter, error) {
	o, err := fileOptions(opts)
	if err != nil {
		return nil, err
	}
	return &FileWriter{opts: o}, nil
}

// Write borrows a record until the call returns.
func (w *FileWriter) Write(r WarcRecord) (WriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return WriteResult{}, os.ErrClosed
	}
	if err := writable(r); err != nil {
		return WriteResult{}, err
	}
	return w.appendRecord(r, nil, 0)
}

// WriteBatch writes records in order without interleaving other requests.
// Rotation may occur between records. On error it returns the successful prefix.
func (w *FileWriter) WriteBatch(records ...WarcRecord) ([]WriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, os.ErrClosed
	}
	for _, r := range records {
		if err := writable(r); err != nil {
			return nil, err
		}
	}
	results := make([]WriteResult, 0, len(records))
	for i, r := range records {
		result, err := w.appendRecord(r, records, i)
		if err != nil {
			return results, err
		}
		results = append(results, result)
	}
	return results, nil
}

func (w *FileWriter) appendRecord(r WarcRecord, batch []WarcRecord, index int) (WriteResult, error) {
	if w.file != nil && w.opts.maxFileSize > 0 && w.wouldExceedMax(r) {
		if err := w.finish(); err != nil {
			return WriteResult{}, err
		}
	}
	if w.file == nil {
		if err := w.createFile(); err != nil {
			return WriteResult{}, err
		}
	}
	h := r.WarcHeader()
	concurrent := w.opts.addConcurrentHeader && len(batch) > 1
	if w.warcInfoID != "" || concurrent {
		h = h.clone()
		if w.warcInfoID != "" {
			h.SetId(WarcWarcinfoID, w.warcInfoID)
		}
		if concurrent {
			for i, other := range batch {
				if i != index {
					h.AddId(WarcConcurrentTo, other.WarcHeader().GetId(WarcRecordID))
				}
			}
		}
	}
	result, err := w.writeOne(r, h)
	if err != nil {
		return WriteResult{}, w.abort(err)
	}
	return result, nil
}

func (w *FileWriter) writeOne(r WarcRecord, h *WarcFields) (WriteResult, error) {
	result, err := w.stream.write(r, h)
	if err != nil {
		return WriteResult{}, err
	}
	if w.opts.flush {
		if err := w.file.Sync(); err != nil {
			return WriteResult{}, err
		}
	}
	result.FileName = w.fileName
	return result, nil
}

func (w *FileWriter) createFile() error {
	dir, name := w.opts.nameGenerator.NewWarcfileName()
	if w.opts.compress {
		name += w.opts.compressSuffix
	}
	path := filepath.Join(dir, name+w.opts.openFileSuffix)
	if hook := w.opts.beforeFileCreationHook; hook != nil {
		if err := hook(path); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return err
	}
	w.file, w.fileName = f, name
	w.stream, err = NewWriter(f, w.opts.config())
	if err != nil {
		return w.abort(err)
	}
	if w.opts.warcInfoFunc != nil {
		if err := w.createWarcInfo(); err != nil {
			return w.abort(err)
		}
	}
	return nil
}

func (w *FileWriter) createWarcInfo() error {
	b := NewRecordBuilder(Warcinfo, w.opts.recordOptions...)
	b.AddWarcHeaderTime(WarcDate, now())
	b.AddWarcHeader(WarcFilename, w.fileName)
	b.AddWarcHeader(ContentType, ApplicationWarcFields)
	if err := w.opts.warcInfoFunc(b); err != nil {
		return errors.Join(err, b.Close())
	}
	rec, _, err := b.Build()
	if err != nil {
		return err
	}
	_, err = w.writeOne(rec, rec.WarcHeader())
	w.warcInfoID = rec.WarcHeader().GetId(WarcRecordID)
	return errors.Join(err, rec.Close())
}

// Rotate publishes the current file. The next write starts a fresh file.
func (w *FileWriter) Rotate() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return os.ErrClosed
	}
	return w.finish()
}

// Close waits for admitted writes and returns the final publication error.
func (w *FileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		w.closeErr = w.finish()
	}
	return w.closeErr
}

func (w *FileWriter) detach() error {
	if w.stream != nil {
		_ = w.stream.Close()
	} // Write already returned any stream error.
	err := w.file.Close()
	w.file, w.stream = nil, nil
	w.fileName, w.warcInfoID = "", ""
	return err
}

func (w *FileWriter) failed(path string, cause error) error {
	err := fmt.Errorf("unfinished file %s: %w", path, cause)
	if hook := w.opts.failedFileHook; hook != nil {
		return errors.Join(err, hook(path, cause))
	}
	return err
}

func (w *FileWriter) abort(cause error) error {
	path := w.file.Name()
	return w.failed(path, errors.Join(cause, w.detach()))
}

func (w *FileWriter) finish() error {
	if w.file == nil {
		return nil
	}
	tmp := w.file.Name()
	final := strings.TrimSuffix(tmp, w.opts.openFileSuffix)
	size, id := w.stream.out.offset, w.warcInfoID
	if err := w.detach(); err != nil {
		return w.failed(tmp, err)
	}
	if published, err := publish(tmp, final); err != nil {
		// Never hand a published archive to the failed-file hook, even if
		// removing the temporary name or syncing the directory failed.
		if !published {
			return w.failed(tmp, err)
		}
		return fmt.Errorf("publish %s: %w", final, err)
	}
	if hook := w.opts.afterFileCreationHook; hook != nil {
		return hook(final, size, id)
	}
	return nil
}

func (w *FileWriter) wouldExceedMax(record WarcRecord) bool {
	rawLen, ok := contentLength(record)
	if !ok {
		return false
	}
	est := rawLen
	if w.opts.compress {
		est = int64(float64(rawLen) * w.opts.expectedCompressionRatio)
	}
	return w.stream.out.offset > 0 && est > w.opts.maxFileSize-w.stream.out.offset
}

func contentLength(r WarcRecord) (int64, bool) {
	s := r.WarcHeader().Get(ContentLength)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

type fileWriterOptions struct {
	maxFileSize              int64
	compress                 bool
	gzipLevel                int
	expectedCompressionRatio float64

	compressSuffix string
	openFileSuffix string
	nameGenerator  WarcFileNameGenerator

	warcInfoFunc           func(recordBuilder WarcRecordBuilder) error
	addConcurrentHeader    bool
	flush                  bool
	beforeFileCreationHook func(fileName string) error
	failedFileHook         func(string, error) error
	afterFileCreationHook  func(fileName string, size int64, warcInfoId string) error
	recordOptions          []WarcRecordOption
}

// FileWriterOption configures how to write WARC files.
type FileWriterOption func(*fileWriterOptions)

func (f FileWriterOption) apply(o *fileWriterOptions) { f(o) }

func defaultFileWriterOptions() fileWriterOptions {
	return fileWriterOptions{
		maxFileSize:              1024 * 1024 * 1024, // 1 GiB
		compress:                 true,
		gzipLevel:                gzip.DefaultCompression,
		expectedCompressionRatio: .5,

		compressSuffix: ".gz",
		openFileSuffix: ".open",
		nameGenerator:  &PatternNameGenerator{},

		addConcurrentHeader: false,
		recordOptions:       []WarcRecordOption{},
	}
}

// WithMaxFileSize sets the max size of the Warc file before creating a new one.
//
// defaults to 1 GiB
func WithMaxFileSize(size int64) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.maxFileSize = size
	}
}

// WithCompression sets if writer should write gzip compressed WARC files.
//
// defaults to true
func WithCompression(compress bool) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.compress = compress
	}
}

// WithCompressionLevel sets the gzip level (-1 through 9) to use for compression.
//
// defaults to gzip.DefaultCompression
func WithCompressionLevel(gzipLevel int) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.gzipLevel = gzipLevel
	}
}

// WithFlush sets if writer should commit each record to stable storage.
//
// defaults to false
func WithFlush(flush bool) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.flush = flush
	}
}

// WithCompressedFileSuffix sets a suffix to be added after the name generated by the WarcFileNameGenerator if compression is on.
//
// defaults to ".gz"
func WithCompressedFileSuffix(suffix string) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.compressSuffix = suffix
	}
}

// WithOpenFileSuffix sets a suffix to be added to the file name while the file is open for writing.
//
// The suffix is automatically removed when the file is closed.
//
// defaults to ".open"
func WithOpenFileSuffix(suffix string) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.openFileSuffix = suffix
	}
}

// WithFileNameGenerator sets the WarcFileNameGenerator to use for generating new Warc file names.
//
// Default is to use a [PatternNameGenerator] with the default pattern.
func WithFileNameGenerator(generator WarcFileNameGenerator) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.nameGenerator = generator
	}
}

// WithExpectedCompressionRatio sets the expected reduction in size when using compression.
//
// This value is used to decide if a record will fit into a Warcfile's MaxFileSize when using compression
// since it's not possible to know this before the record is written. If the value is far from the actual size reduction,
// an under- or overfilled file might be the result.
//
// defaults to .5 (half the uncompressed size)
func WithExpectedCompressionRatio(ratio float64) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.expectedCompressionRatio = ratio
	}
}

// WithWarcInfoFunc sets a warcinfo-record generator function to be called for every new WARC-file created.
//
// The function receives a [WarcRecordBuilder] which is prepopulated with WARC-Record-ID, WARC-Type, WARC-Date and Content-Type.
// After the submitted function returns, Content-Length and WARC-Block-Digest fields are calculated.
//
// When this option is set, records written to the warcfile will have the WARC-Warcinfo-ID automatically set to point
// to the generated warcinfo record.
//
// Use [WithRecordOptions] to modify the options used to create the WarcInfo record.
//
// defaults nil (no generation of warcinfo record)
func WithWarcInfoFunc(f func(recordBuilder WarcRecordBuilder) error) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.warcInfoFunc = f
	}
}

// WithAddWarcConcurrentToHeader configures if records written in the same call to WriteBatch should have WARC-Concurrent-To
// headers added for cross-reference.
//
// default false
func WithAddWarcConcurrentToHeader(addConcurrentHeader bool) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.addConcurrentHeader = addConcurrentHeader
	}
}

// WithRecordOptions sets the options to use for creating WarcInfo records.
//
// See WithWarcInfoFunc
func WithRecordOptions(opts ...WarcRecordOption) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.recordOptions = opts
	}
}

// WithBeforeFileCreationHook sets a function to be called before a new file is created.
//
// The function receives the file name of the new file.
func WithBeforeFileCreationHook(f func(fileName string) error) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.beforeFileCreationHook = f
	}
}

// WithAfterFileCreationHook runs after a file is closed and published successfully.
//
// The function receives the file name of the new file, the size of the file and the WARC-Warcinfo-ID.
func WithAfterFileCreationHook(f func(fileName string, size int64, warcInfoId string) error) FileWriterOption {
	return func(o *fileWriterOptions) {
		o.afterFileCreationHook = f
	}
}

// WithFailedFileHook reports a retained temporary file after closing it.
// The hook receives the original failure and may return an additional error.
func WithFailedFileHook(hook func(path string, cause error) error) FileWriterOption {
	return func(o *fileWriterOptions) { o.failedFileHook = hook }
}
