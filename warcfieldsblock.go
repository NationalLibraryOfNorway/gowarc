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
	"io"
	"slices"
	"sync"
)

type WarcFieldsBlock interface {
	Block
	WarcFields() *WarcFields
}

type warcFieldsBlock struct {
	content        []byte
	digestOnce     sync.Once
	warcFields     *WarcFields
	blockDigest    *digest
	resourceDigest *digest
}

func (block *warcFieldsBlock) IsCached() bool {
	return true
}

func (block *warcFieldsBlock) Cache() error {
	return nil
}
func (block *warcFieldsBlock) Close() error {
	return nil
}

func (block *warcFieldsBlock) WarcFields() *WarcFields {
	return block.warcFields
}

func (block *warcFieldsBlock) RawBytes() (io.Reader, error) {
	return bytes.NewReader(block.content), nil
}

func (block *warcFieldsBlock) BlockDigest() string {
	block.digestOnce.Do(func() {
		if _, err := block.blockDigest.Write(block.content); err != nil {
			panic(err)
		}
		if d := block.resourceDigest; d != nil && d.name != block.blockDigest.name {
			_, _ = d.Write(block.content)
		}
	})
	return block.blockDigest.format()
}

func (block *warcFieldsBlock) Size() int64 {
	return int64(len(block.content))
}

func (block *warcFieldsBlock) Write(w io.Writer) (n int64, err error) {
	m, err := block.warcFields.Write(w)
	n += m
	if err != nil {
		return
	}
	k, err := w.Write(crlf)
	n += int64(k)
	if err != nil {
		return
	}
	return
}

func newWarcFieldsBlock(options *warcRecordOptions, h *WarcFields, rb io.Reader, d, resource *digest) (WarcFieldsBlock, []error, error) {
	var validation []error
	wfb := &warcFieldsBlock{blockDigest: d, resourceDigest: resource}
	var err error
	wfb.content, err = io.ReadAll(rb)
	if err != nil {
		if options.rawBlockFallback || options.errSyntax == ErrFail {
			return nil, nil, err
		}
		if options.errSyntax == ErrWarn {
			validation = append(validation, err)
		}
	}
	probe := *options
	if options.rawBlockFallback {
		probe.errSyntax = ErrWarn
	}
	p := &warcfieldsParser{Options: &probe}
	reader := bufio.NewReader(bytes.NewReader(wfb.content))
	var issues []error
	wfb.warcFields, issues, err = p.Parse(reader)
	if err != nil {
		return nil, nil, err
	}
	if len(issues) == 0 {
		return wfb, validation, nil
	}
	// Re-serialization is safe only when every field parsed and no bytes
	// follow the blank line. Never discard a malformed line to repair another.
	_, end := reader.Peek(1)
	safe := len(validation) == 0 && options.fixWarcFieldsBlockErrors && end == io.EOF && !slices.ContainsFunc(issues, func(e error) bool { return !p.isLineEndingError(e) })
	if !safe && options.rawBlockFallback {
		kind := BlockParseFailure
		if e, ok := issues[0].(*SyntaxError); ok && e.Kind == FieldDecoding {
			kind = BlockFieldDecoding
		}
		return nil, nil, &RawBlockFallbackError{Content: EmbeddedWARCFields, Kind: kind, Err: issues[0]}
	}
	var trigger *RepairedError
	for _, issue := range issues {
		finding := newWrappedSyntaxError("error in warc fields block", issue)
		if options.errBlock == ErrFail {
			return wfb, validation, finding
		}
		if safe {
			trigger = correction(RepairWarcFields, finding, "", "", "")
			if options.errBlock == ErrWarn || options.reportRepairs {
				validation = append(validation, options.finding(trigger))
			}
		} else if options.errBlock == ErrWarn {
			validation = append(validation, finding)
		}
	}
	if safe {
		var b bytes.Buffer
		if _, err = wfb.WarcFields().Write(&b); err != nil {
			return nil, nil, err
		}
		if bytes.HasSuffix(wfb.content, []byte("\n\n")) || bytes.HasSuffix(wfb.content, []byte("\n\r\n")) {
			b.Write(crlf)
		}
		deps, err := options.repairBlock(h, d, resource, wfb.content, b.Bytes(), trigger)
		if err != nil {
			return nil, nil, err
		}
		validation = append(validation, deps...)
		wfb.content = b.Bytes()
	}
	return wfb, validation, nil
}
