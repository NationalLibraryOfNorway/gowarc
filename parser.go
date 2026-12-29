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
	"bufio"
	"bytes"
	"fmt"
	"io"

	"github.com/nationallibraryofnorway/gowarc/v7/internal/countingreader"
)

// parser consumes one uncompressed WARC at the current boundary.
type parser struct {
	opts             *warcRecordOptions
	warcFieldsParser warcfieldsParser
}

func (u *parser) readRecord(r *bufio.Reader, frame *recordFrame) (validation []error, err error) {
	var vErr error
	var buf []byte
	lineNumber := 0

	// Find WARC version
	buf, err = r.ReadBytes('\n')
	if err != nil {
		err = framingError(RecordVersion, "", err)
		return
	}
	lineNumber++

	if !isWARCMagic(buf) {
		err = &SyntaxError{Kind: MissingVersion, Location: VersionLine, Msg: "missing record version", Line: lineNumber}
		return
	}

	var version *WarcVersion

	v := bytes.TrimSuffix(bytes.TrimSuffix(buf[5:], []byte{lf}), []byte{cr})
	if bytes.Equal(v, v1_0) {
		version = V1_0
	} else if bytes.Equal(v, v1_1) {
		version = V1_1
	} else {
		version = &WarcVersion{txt: string(bytes.TrimSpace(v))}
		vErr = &SyntaxError{Kind: UnsupportedVersion, Location: VersionLine, Msg: fmt.Sprintf("unsupported WARC version: %v", version), Line: lineNumber}

		switch u.opts.errSpec {
		case ErrWarn:
			validation = append(validation, vErr)
		case ErrFail:
			err = vErr
			return
		}
	}

	if !bytes.HasSuffix(buf, crlf) && u.opts.errSyntax > ErrIgnore {
		sErr := newSyntaxErrorAtLine(
			fmt.Sprintf("missing carriage return on line %q", bytes.TrimSpace(buf)),
			lineNumber,
		)
		sErr.Kind, sErr.Location = MissingCR, VersionLine
		if u.opts.errSyntax == ErrFail {
			err = sErr
			return
		}
		if u.opts.fixSyntaxErrors && u.opts.reportRepairs {
			// The version line is always serialized with CRLF.
			validation = append(validation, correction(RepairSyntax, sErr, "", "", ""))
		} else {
			validation = append(validation, sErr)
		}
	}

	// Parse WARC header
	u.warcFieldsParser.lineNumber = lineNumber
	var wf *WarcFields
	var parseValidation []error
	wf, parseValidation, err = u.warcFieldsParser.Parse(r)
	if u.opts.fixSyntaxErrors && u.opts.reportRepairs {
		for i, finding := range parseValidation {
			if u.warcFieldsParser.isLineEndingError(finding) {
				parseValidation[i] = correction(RepairSyntax, finding, "", "", "")
			}
		}
	}
	validation = append(validation, parseValidation...)
	if err != nil {
		return
	}
	var rt RecordType
	var headerValidation []error
	if u.opts.partialRecords {
		frame.originalHeader = wf.clone()
	}
	rt, headerValidation, err = validateHeader(wf, version, u.opts)
	validation = append(validation, headerValidation...)
	if err != nil {
		return
	}

	record := &warcRecord{
		opts:       u.opts,
		version:    version,
		headers:    wf,
		recordType: rt,
	}

	frame.record = record
	if u.opts.partialRecords || u.opts.rawBlockFallback {
		err = frame.storeBlock(r)
	} else if u.opts.headerOnly {
		err = drainBlock(r, wf)
	} else {
		var blockValidation []error
		blockValidation, err = record.readBlock(r)
		validation = append(validation, blockValidation...)
	}
	if err != nil {
		return
	}

	// Validate end of record marker
	buf, vErr = r.Peek(4)
	if vErr != nil {
		frame.marker = buf
		err = markerError(buf, vErr)
		return
	}
	if bytes.Equal(buf, crlfcrlf) {
		_, _ = r.Discard(4)
	} else {
		vErr = framingError(RecordTerminator, "", fmt.Errorf("invalid end of record marker. Expected %q, was %q", crlfcrlf, buf))
	}
	if vErr != nil {
		switch u.opts.errSpec {
		case ErrFail:
			err = vErr
			return
		case ErrWarn:
			validation = append(validation, vErr)
		}
	}
	return
}

// blockSource remembers physical read failures even if a content parser
// interprets the failure as the end of its own bounded input.
type blockSource struct {
	r   io.Reader
	err error
}

func (s *blockSource) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	s.err = err
	return n, err
}

func (record *warcRecord) readBlock(r io.Reader) (validation []error, err error) {
	record.closer = func() error {
		if record.block != nil {
			return record.block.Close()
		}
		return nil
	}

	length, _ := record.headers.GetInt64(ContentLength)
	source := &blockSource{r: r}
	content := countingreader.NewLimited(source, length)
	defer func() {
		if source.err != nil {
			err = blockReadError(length, content.N(), source.err)
		}
	}()
	validation, err = record.parseBlock(content)
	if err != nil {
		return validation, err
	}

	digestValidation, err := record.ValidateDigest()
	validation = append(validation, digestValidation...)
	if err != nil {
		return validation, err
	}

	// Keep the block readable after advancing the shared stream, even when
	// digest validation skipped caching.
	if !record.block.IsCached() {
		if err := record.block.Cache(); err != nil {
			return validation, err
		}
	}

	// Discard any remaining bytes in block not read by parseBlock.
	_, err = io.Copy(io.Discard, content)
	return validation, err
}

func drainBlock(r io.Reader, headers *WarcFields) error {
	length, err := parseHeaderDecimal(headers.Get(ContentLength))
	if err != nil {
		return invalidHeader(ContentLength, err)
	}
	n, err := io.Copy(io.Discard, io.LimitReader(r, length))
	return blockReadError(length, n, err)
}
