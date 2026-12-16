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

import "io"

// WriteRecord serializes one complete uncompressed WARC record. The caller
// owns both arguments. The count includes framing, even on partial writes.
func WriteRecord(w io.Writer, record WarcRecord) (int64, error) {
	if err := writable(record); err != nil {
		return 0, err
	}
	out := countedWriter{dst: w}
	err := serialize(&out, record, record.WarcHeader())
	return out.offset, err
}

func writable(r WarcRecord) error {
	if rec, ok := r.(*warcRecord); ok && rec.incomplete != nil {
		return rec.incomplete
	}
	if r == nil || r.Block() == nil {
		return ErrBlockUnavailable
	}
	return nil
}

func serialize(w io.Writer, record WarcRecord, header *WarcFields) error {
	if _, err := io.WriteString(w, record.Version().String()); err != nil {
		return err
	}
	if _, err := w.Write(crlf); err != nil {
		return err
	}
	if _, err := header.Write(w); err != nil {
		return err
	}
	if _, err := w.Write(crlf); err != nil {
		return err
	}
	if _, err := writeBlockContent(w, record.Block()); err != nil {
		return err
	}
	_, err := w.Write(crlfcrlf)
	return err
}

func writeBlockContent(w io.Writer, block Block) (int64, error) {
	switch b := block.(type) {
	case *httpRequestBlock:
		return b.writeRaw(w)
	case *httpResponseBlock:
		return b.writeRaw(w)
	}
	r, err := block.RawBytes()
	if err != nil {
		return 0, err
	}
	return io.Copy(w, r)
}
