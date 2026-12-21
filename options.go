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
	"uuid"

	"github.com/nationallibraryofnorway/gowarc/v6/internal/diskbuffer"
	"github.com/nationallibraryofnorway/whatwg-url/url"
)

type warcRecordOptions struct {
	warcVersion              *WarcVersion
	errSyntax                ErrorPolicy
	errSpec                  ErrorPolicy
	errUnknownRecordType     ErrorPolicy
	errBlock                 ErrorPolicy
	skipParseBlock           bool
	headerOnly               bool
	recordRecovery           bool
	rawBlockFallback         bool
	explicitSkip             bool
	partialRecords           bool
	reportRepairs            bool
	keepUnknownDigests       bool
	addMissingRecordId       bool
	recordIdFunc             func() (string, error)
	addMissingContentLength  bool
	addMissingDigest         bool
	fixContentLength         bool
	fixDigest                bool
	legacyChunkedDigest      bool
	fixLegacyChunkedDigest   bool
	fixSyntaxErrors          bool
	fixWarcFieldsBlockErrors bool
	defaultDigestAlgorithm   string
	defaultDigestEncoding    DigestEncoding
	digestEncodingSet        bool
	bufferOptions            []diskbuffer.Option
	urlParserOptions         []url.ParserOption
}

// ErrorPolicy describes how to handle WARC record errors.
type ErrorPolicy int8

const (
	ErrIgnore ErrorPolicy = 0 // Ignore the given error.
	ErrWarn   ErrorPolicy = 1 // Ignore given error, but submit a warning.
	ErrFail   ErrorPolicy = 2 // Fail on given error.
)

// defaultIdGenerator is the default function used to generate record ids.
var defaultIdGenerator = func() (string, error) {
	return "urn:uuid:" + uuid.NewV4().String(), nil
}

// WarcRecordOption configures validation, marshaling and unmarshaling of WARC records.
type WarcRecordOption func(*warcRecordOptions)

func (f WarcRecordOption) apply(o *warcRecordOptions) { f(o) }

func defaultWarcRecordOptions() warcRecordOptions {
	defaultDigestAlgorithm := normalizeAlgorithmName("sha256")
	return warcRecordOptions{
		warcVersion:              V1_1,
		errSyntax:                ErrWarn,
		errSpec:                  ErrWarn,
		errUnknownRecordType:     ErrWarn,
		errBlock:                 ErrIgnore,
		skipParseBlock:           false,
		addMissingRecordId:       false,
		recordIdFunc:             defaultIdGenerator,
		addMissingContentLength:  false,
		addMissingDigest:         false,
		defaultDigestAlgorithm:   defaultDigestAlgorithm,
		defaultDigestEncoding:    recommendedEncoding(defaultDigestAlgorithm),
		fixContentLength:         false,
		fixDigest:                false,
		fixSyntaxErrors:          false,
		fixWarcFieldsBlockErrors: false,
	}
}

// New creates a new configuration with the supplied warcRecordOptions.
func newOptions(opts ...WarcRecordOption) *warcRecordOptions {
	o := defaultWarcRecordOptions()
	for _, opt := range opts {
		opt.apply(&o)
	}
	if o.rawBlockFallback && !o.explicitSkip {
		o.skipParseBlock = false
	}
	if !o.digestEncodingSet {
		o.defaultDigestEncoding = recommendedEncoding(o.defaultDigestAlgorithm)
	}
	return &o
}

// WithVersion sets the WARC version to use for new records.
//
// defaults to WARC/1.1
func WithVersion(version *WarcVersion) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.warcVersion = version
	}
}

// WithSyntaxErrorPolicy sets the policy for handling syntax errors in WARC records.
//
// defaults to ErrWarn
func WithSyntaxErrorPolicy(policy ErrorPolicy) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errSyntax = policy
	}
}

// WithSpecViolationPolicy sets the policy for handling violations of the WARC specification in WARC records.
//
// defaults to ErrWarn
func WithSpecViolationPolicy(policy ErrorPolicy) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errSpec = policy
	}
}

// WithUnknownRecordTypePolicy sets the policy for handling unknown record types.
//
// defaults to ErrWarn
func WithUnknownRecordTypePolicy(policy ErrorPolicy) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errUnknownRecordType = policy
	}
}

// WithBlockErrorPolicy sets the policy for handling errors in block parsing.
//
// For most records this is the content fetched from the original source and errors here should be ignored.
//
// defaults to ErrIgnore
func WithBlockErrorPolicy(policy ErrorPolicy) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errBlock = policy
	}
}

// WithAddMissingRecordId sets if missing WARC-Record-ID header should be generated.
//
// When creating records with [NewRecordBuilder], missing WARC-Record-ID is always generated.
// This option primarily affects parsing/unmarshalling behavior.
//
// defaults to false
func WithAddMissingRecordId(addMissingRecordId bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.addMissingRecordId = addMissingRecordId
	}
}

// WithRecordIdFunc sets a function for generating WARC-Record-ID if AddMissingRecordId is true.
//
// Expected output is a valid URI without the surrounding '<' and '>' as described in the WARC spec
// (https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1/#warc-record-id-mandatory)
//
// defaults to generating uuid
func WithRecordIdFunc(recordIdFunc func() (string, error)) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.recordIdFunc = recordIdFunc
	}
}

// WithAddMissingContentLength sets if missing Content-Length header should be calculated.
//
// When creating records with [NewRecordBuilder], missing Content-Length is always set.
// With NewRecordBuilderFromHeader this option uses the independently supplied
// block size. A stream reader still needs the length to locate the block.
//
// defaults to false
func WithAddMissingContentLength(addMissingContentLength bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.addMissingContentLength = addMissingContentLength
	}
}

// WithAddMissingDigest sets if missing Block digest and eventually Payload digest header fields should be calculated.
//
// Only digest fields are controlled by this option. Record ID and Content-Length are always set for records
// created with [NewRecordBuilder] when missing.
//
// defaults to false
func WithAddMissingDigest(addMissingDigest bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.addMissingDigest = addMissingDigest
	}
}

// WithDefaultDigestAlgorithm sets which algorithm to use for digest generation.
//
// Valid values: 'md5', 'sha1', 'sha256' and 'sha512'.
//
// defaults to sha256
func WithDefaultDigestAlgorithm(defaultDigestAlgorithm string) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.defaultDigestAlgorithm = normalizeAlgorithmName(defaultDigestAlgorithm)
	}
}

// WithDefaultDigestEncoding sets which encoding to use for digest generation.
//
// Valid values: Base16, Base32 and Base64.
//
// Note: Base64 may violate strict WARC digest-value token grammar because
// Base64 output can contain '/' characters. Generated Base64 digest values
// are encoded without padding so no '=' characters will be present.
//
// By default, the spec-recommended encoding per algorithm is used:
// SHA-1 uses uppercase Base32, all others use lowercase Base16.
func WithDefaultDigestEncoding(defaultDigestEncoding DigestEncoding) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.defaultDigestEncoding = defaultDigestEncoding
		o.digestEncodingSet = true
	}
}

// WithFixContentLength sets if a ContentLength header with value which do not match the actual content length should be set to the real value.
//
// # This will not have any impact if SpecViolationPolicy is ErrIgnore
//
// defaults to false
func WithFixContentLength(fixContentLength bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.fixContentLength = fixContentLength
	}
}

// WithFixDigest sets if a BlockDigest header or a PayloadDigest header with a value which do not match the actual content should be recalculated.
//
// # This will not have any impact if SpecViolationPolicy is ErrIgnore
//
// defaults to false
func WithFixDigest(fixDigest bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.fixDigest = fixDigest
	}
}

// WithFixSyntaxErrors sets if an attempt to fix syntax errors should be done when those are detected.
//
// # This will not have any impact if SyntaxErrorPolicy is ErrIgnore
//
// defaults to false
func WithFixSyntaxErrors(fixSyntaxErrors bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.fixSyntaxErrors = fixSyntaxErrors
	}
}

// WithFixWarcFieldsBlockErrors sets if an attempt to fix syntax errors in warcfields block should be done when those are detected.
//
// A warcfields block is typically generated by a web crawler. An error in this context suggests a potential bug in the crawler's WARC writer.
//
// defaults to false
func WithFixWarcFieldsBlockErrors(fixWarcFieldsBlockErrors bool) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.fixWarcFieldsBlockErrors = fixWarcFieldsBlockErrors
	}
}

// WithSkipParseBlock sets parser to skip detecting known block types.
//
// This implies that no payload digest can be computed.
func WithSkipParseBlock() WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.explicitSkip = true
		o.skipParseBlock = true
	}
}

// WithRawBlockFallback preserves complete blocks whose embedded content
// cannot be parsed. A [RawBlockFallbackError] finding accompanies the generic
// block. The stored bytes remain available via [Block.RawBytes] until Close.
// This enables content parsing even with [WithNoValidation], unless explicitly
// skipped with [WithSkipParseBlock]. Incompatible with [WithHeaderOnly].
func WithRawBlockFallback() WarcRecordOption {
	return func(o *warcRecordOptions) { o.rawBlockFallback = true }
}

// WithPartialRecords retains the available bytes of an incomplete record
// when its header and declared block length are usable. Readers return the
// record alongside an [IncompleteRecordError]. Close the record even on error.
// The parsed header is preserved. The block provides raw bytes only, without
// content parsing, digest validation or repair. Complete records are parsed
// normally. This uses the configured block buffer and requires full reads.
func WithPartialRecords() WarcRecordOption {
	return func(o *warcRecordOptions) { o.partialRecords = true }
}

// WithRecordRecovery scans past unexpected bytes at a record boundary to
// find the next WARC signature or, on physical input, gzip signature. A [SkippedBytesError] is reported in
// [Record.Validation],
// even with [WithNoValidation]. CR and LF padding needs no recovery.
//
// Recovery does not suppress truncation, read errors or record parsing errors.
// If no signature follows the skipped bytes, the reader returns [ErrNoRecord].
func WithRecordRecovery() WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.recordRecovery = true
	}
}

// WithHeaderOnly makes readers parse WARC headers and discard the content block.
// It applies to [Open] and [NewReader].
//
// An unusable Content-Length or a short block is fatal.
// [WithPartialRecords] and [WithRawBlockFallback] require
// access to the content block and are incompatible with header-only reads.
// Gzip members are decompressed and their trailers are verified.
//
// The returned record's [WarcRecord.Block] is nil. Block parsing, caching,
// digest validation, and repairs that require the block are skipped.
func WithHeaderOnly() WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.headerOnly = true
	}
}

// WithNoValidation sets the parser to do as little validation as possible.
//
// This option is for parsing as fast as possible and being as lenient as possible.
// Full reads still buffer the block until the record is closed. For streamed
// generic blocks, hashing is deferred until [Block.BlockDigest] is called
// unless digest generation is requested. Use [WithHeaderOnly] to discard
// content when only headers and positions are needed.
//
// Settings implied by this option are:
//
//	SyntaxErrorPolicy = ErrIgnore
//	SpecViolationPolicy = ErrIgnore
//	UnknownRecordPolicy = ErrIgnore
//	SkipParseBlock = true
func WithNoValidation() WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errSyntax = ErrIgnore
		o.errSpec = ErrIgnore
		o.errUnknownRecordType = ErrIgnore
		o.skipParseBlock = true
	}
}

// WithStrictValidation sets the parser to fail on first error or violation of WARC specification.
//
// Settings implied by this option are:
//
//	SyntaxErrorPolicy = ErrFail
//	SpecViolationPolicy = ErrFail
//	UnknownRecordPolicy = ErrFail
//	SkipParseBlock = false
func WithStrictValidation() WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.errSyntax = ErrFail
		o.errSpec = ErrFail
		o.errUnknownRecordType = ErrFail
		o.skipParseBlock = false
		o.explicitSkip = false
	}
}

// WithBufferTmpDir sets the directory to use for temporary files.
//
// If not set or dir is the empty string then the default directory for temporary files is used (see os.TempDir).
func WithBufferTmpDir(dir string) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.bufferOptions = append(o.bufferOptions, diskbuffer.WithTmpDir(dir))
	}
}

// WithBufferMaxMemBytes sets the maximum amount of memory a buffer is allowed to use before overflowing to disk.
//
// defaults to 1 MiB
func WithBufferMaxMemBytes(size int64) WarcRecordOption {
	return func(o *warcRecordOptions) {
		//  TODO : change interface from int64 to int and remove the cast here
		o.bufferOptions = append(o.bufferOptions, diskbuffer.WithMaxMemBytes(int(size)))
	}
}

// WithUrlParserOptions configures URI validation for URI headers and the URIs
// inside bracketed WARC record IDs and references. Options from repeated calls
// are appended in order. Validation never replaces the original URI text with
// its parsed or normalized form, and identifier brackets are checked separately.
//
// By default, recoverable WHATWG validation issues are accepted. Use
// url.WithFailOnValidationError to reject them according to WithSpecViolationPolicy.
func WithUrlParserOptions(opts ...url.ParserOption) WarcRecordOption {
	return func(o *warcRecordOptions) {
		o.urlParserOptions = append(o.urlParserOptions, opts...)
	}
}

// WithLegacyChunkedDigest identifies historical payload digests over a complete
// chunked HTTP body, including framing. It does not change the entity digest
// or the stored label. See [LegacyChunkedDigestError].
func WithLegacyChunkedDigest(enabled bool) WarcRecordOption {
	return func(o *warcRecordOptions) { o.legacyChunkedDigest = enabled }
}

// WithFixLegacyChunkedDigest enables recognition and, under ErrWarn, corrects
// only verified legacy labels. WithFixDigest(true) still repairs other digests.
func WithFixLegacyChunkedDigest(enabled bool) WarcRecordOption {
	return func(o *warcRecordOptions) { o.fixLegacyChunkedDigest = enabled }
}
