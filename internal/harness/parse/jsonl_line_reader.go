package parse

// Lector de líneas JSONL en STREAMING por offset (R13a/R13, §3.1 jsonl_line_schema):
//
//   - el archivo se lee INCREMENTALMENTE desde el cursor (offset de la pasada
//     anterior): JAMÁS se carga el archivo entero (líneas de cientos de KB/MB
//     son normales: el contenido completo vive dentro de una línea);
//   - BOM inicial y CRLF/LF se toleran SIN romper los offsets del cursor
//     (los offsets son siempre bytes reales del archivo);
//   - la ÚLTIMA línea truncada (append concurrente del harness) se entrega
//     marcada como incompleta: el llamador la descarta y devuelve el cursor
//     al INICIO de esa línea para re-parsearla en la próxima pasada (R13d);
//   - redacción por campos, nunca sobre la línea cruda (D1): esta capa solo
//     transporta bytes de la línea ACTUAL (§1.1 p3: "nunca entra en memoria
//     más allá de la línea/fila que se está parseando").

import (
	"bufio"
	"fmt"
	"io"
	"os"
)

// bom es el UTF-8 BOM (EF BB BF) que claude-code puede escribir al inicio del
// transcript; se salta SOLO cuando el cursor arranca en 0 (R13b).
var bom = []byte{0xEF, 0xBB, 0xBF}

// lineChunk es una línea entregada por el lector streaming.
type lineChunk struct {
	Start    int64  // offset de la línea en el archivo (bytes)
	End      int64  // offset del PRÓXIMO byte a leer tras la línea (incluye \n si existe)
	Raw      []byte // contenido SIN terminador (sin \r\n / \n; sin BOM)
	Complete bool   // false = última línea sin \n (posible append truncado, R13d)
}

// lineReader lee un archivo por líneas desde un offset, tolerando BOM/CRLF/LF.
// Cada llamada a next() entrega UNA línea: la memoria acotada es la línea
// actual (R13a), nunca el archivo.
type lineReader struct {
	f       *os.File
	br      *bufio.Reader
	offset  int64
	skipBOM bool
}

// openLineReader abre path y posiciona el cursor en start. Con start == 0 se
// salta el BOM si existe; con start > 0 (reanudación por offset) NO hay BOM
// que saltar (el BOM solo existe al inicio del archivo).
func openLineReader(path string, start int64) (*lineReader, error) {
	f, err := os.Open(path) // SOLO lectura; jamás escritura en el árbol del harness
	if err != nil {
		return nil, fmt.Errorf("parse: abriendo transcript: %w", err)
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			f.Close()
			return nil, fmt.Errorf("parse: seek a offset %d: %w", start, err)
		}
	}
	return &lineReader{
		f:      f,
		br:     bufio.NewReaderSize(f, 64*1024),
		offset: start,
		// BOM: solo con arranque en 0. Si hay BOM, next() lo consume.
		skipBOM: start == 0,
	}, nil
}

// next entrega la siguiente línea. Devuelve io.EOF al terminar.
// Costo de memoria: una línea (los transcripts tienen líneas de cientos de
// KB/MB con contenido completo: es el presupuesto del diseño, R13a).
func (lr *lineReader) next() (lineChunk, error) {
	// BOM inicial (R13b): se salta una única vez, sin corromper el offset
	// lógico del resto (el cursor salta exactamente los 3 bytes del BOM).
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
	// Sin terminador y con datos = última línea posiblemente truncada
	// (append concurrente, R13d): se entrega igual, el llamador decide.
	content := raw
	if complete {
		content = raw[:len(raw)-1] // quita '\n'
	}
	// CRLF/LF (R13b): quita '\r' final si lo hay; los offsets ya fueron
	// contados en BYTES reales y no se rompen.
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
