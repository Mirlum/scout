package parse

// JSONL line reader with offset-based STREAMING (R13a/R13, §3.1 jsonl_line_schema):
//
//   - the file is read INCREMENTALLY from the cursor (the offset from the
//     previous pass): the complete file is NEVER loaded (lines of hundreds
//     of KB/MB are normal: the complete content lives within one line);
//   - an initial BOM and CRLF/LF are tolerated WITHOUT breaking cursor offsets
//     (the offsets are always actual file bytes);
//   - the LAST truncated line (concurrent harness append) is delivered
//     marked as incomplete: the caller discards it and returns the cursor
//     to the START of that line to re-parse it on the next pass (R13d);
//   - field-level redaction, never on the raw line (D1): this layer only
//     transports the CURRENT line's bytes (§1.1 p3: "it never enters memory
//     beyond the line/row being parsed").

import (
	"bufio"
	"fmt"
	"io"
	"os"
)

// bom is the UTF-8 BOM (EF BB BF) that claude-code may write at the start of
// the transcript; it is skipped ONLY when the cursor starts at 0 (R13b).
var bom = []byte{0xEF, 0xBB, 0xBF}

// lineChunk is a line delivered by the streaming reader.
type lineChunk struct {
	Start    int64  // line offset in the file (bytes)
	End      int64  // offset of the NEXT byte to read after the line (includes \n if present)
	Raw      []byte // content WITHOUT terminator (without \r\n / \n; without BOM)
	Complete bool   // false = last line without \n (possible truncated append, R13d)
}

// lineReader reads a file line by line from an offset, tolerating BOM/CRLF/LF.
// Each call to next() delivers ONE line: the bounded memory is the current
// line (R13a), never the file.
type lineReader struct {
	f       *os.File
	br      *bufio.Reader
	offset  int64
	skipBOM bool
}

// openLineReader opens path and positions the cursor at start. With
// start == 0 it skips the BOM if present; with start > 0 (offset resumption)
// there is NO BOM to skip (the BOM only exists at the start of the file).
func openLineReader(path string, start int64) (*lineReader, error) {
	f, err := os.Open(path) // READ ONLY; never write in the harness tree
	if err != nil {
		return nil, fmt.Errorf("parse: abriendo transcript: %w", err)
	}
	lr, err := newLineReader(f, start, -1)
	if err != nil {
		f.Close()
		return nil, err
	}
	return lr, nil
}

// newLineReader positions an ALREADY OPEN handle at start and wraps it in the
// line reader. The handle becomes owned by the lineReader (close closes it):
// the caller must NOT close it.
//
// It is used from the budget path (§9.4): the source is opened ONCE, and
// that same handle provides the size (fstat), file-id, and content — before
// there were up to five syscalls per source (existence + size + file-id +
// read open), and under an event storm that was the daemon's dominant cost.
//
// remaining: the bytes left to read (-1 = unknown). The buffer is sized to
// what must be read (64 KB maximum): allocating 64 KB to read one byte was
// pointless GC pressure under an event storm.
func newLineReader(f *os.File, start, remaining int64) (*lineReader, error) {
	if f == nil {
		return nil, fmt.Errorf("parse: handle nulo")
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, fmt.Errorf("parse: seek a offset %d: %w", start, err)
		}
	}
	size := 64 * 1024
	if remaining >= 0 && remaining < int64(size) {
		size = int(remaining)
		if size < 512 {
			size = 512
		}
	}
	return &lineReader{
		f:      f,
		br:     bufio.NewReaderSize(f, size),
		offset: start,
		// BOM: only when starting at 0. If present, next() consumes it.
		skipBOM: start == 0,
	}, nil
}

// next delivers the next line. Returns io.EOF when finished.
// Memory cost: one line (transcripts have lines of hundreds of KB/MB with
// complete content: this is the design budget, R13a).
func (lr *lineReader) next() (lineChunk, error) {
	// Initial BOM (R13b): it is skipped once, without corrupting the logical
	// offset of the rest (the cursor skips exactly the BOM's 3 bytes).
	if lr.skipBOM {
		lr.skipBOM = false
		peek, err := lr.br.Peek(3)
		if err == nil && len(peek) == 3 && peek[0] == bom[0] && peek[1] == bom[1] && peek[2] == bom[2] {
			if _, err := io.ReadFull(lr.br, peek); err != nil {
				return lineChunk{}, err
			}
			lr.offset += int64(len(peek))
		}
	}
	start := lr.offset
	raw, err := lr.br.ReadBytes('\n')
	if len(raw) == 0 && err != nil {
		if err == io.EOF {
			return lineChunk{}, io.EOF
		}
		return lineChunk{}, fmt.Errorf("parse: leyendo transcript: %w", err)
	}
	lr.offset += int64(len(raw))
	complete := raw[len(raw)-1] == '\n'
	// No terminator and with data = possibly truncated last line
	// (concurrent append, R13d): it is delivered as-is; the caller decides.
	content := raw
	if complete {
		content = raw[:len(raw)-1] // remove '\n'
	}
	// CRLF/LF (R13b): remove the final '\r' if present; the offsets were
	// already counted in actual BYTES and are not broken.
	if len(content) > 0 && content[len(content)-1] == '\r' {
		content = content[:len(content)-1]
	}
	return lineChunk{
		Start:    start,
		End:      lr.offset,
		Raw:      content,
		Complete: complete,
	}, nil
}

func (lr *lineReader) close() error { return lr.f.Close() }
