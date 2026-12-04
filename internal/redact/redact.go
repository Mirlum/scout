package redact

// Política de redacción §6.2 — tres capas, la privacidad es GATE:
//
//  1. Allowlist cerrada: solo los campos de `allow` del manifiesto pasan;
//     TODO lo demás se descarta EN LA FRONTERA, sin logging de lo descartado.
//  2. (En el extractor, anterior a esta capa) el cuerpo/transcript JAMÁS
//     entra a estructuras de datos del daemon; esta capa además re-checa que
//     ningún campo de contenido esté declarado en la allowlist (New rechaza).
//  3. Hash local: los campos de `hash` (rutas y slugs de proyecto) NUNCA se
//     persisten en claro: HMAC-SHA256 con la clave local → project_hash.
//
// NUNCA se guarda (ni en buffer ni en logs ni en attrs) — §6.2: contenido de
// transcript, args/resultados de tools, rutas absolutas en claro en
// cursors.fuente o agent_id (C4), líneas crudas en errores de parser (D1).
// El canario de privacidad (§9.2) barre todo esto.

import (
	"fmt"
	"regexp"
	"strings"
)

// Redactor aplica las capas de §6.2 sobre los campos extraídos por el parser.
type Redactor struct {
	allow         map[string]struct{} // campos exactos permitidos (§3.1 `allow`)
	allowPrefixes map[string]struct{} // ancestros de campos anidados (p. ej. "usage" por "usage.input_tokens")
	hash          map[string]struct{} // campos a hashificar (§3.1 `hash`)
	hashPrefixes  map[string]struct{}
	key           *Key
}

func splitExactYPrefijos(fields []string) (exact, prefijos map[string]struct{}) {
	exact = make(map[string]struct{}, len(fields))
	prefijos = make(map[string]struct{})
	for _, f := range fields {
		exact[f] = struct{}{}
		partes := strings.Split(f, ".")
		for i := 1; i < len(partes); i++ {
			prefijos[strings.Join(partes[:i], ".")] = struct{}{}
		}
	}
	return exact, prefijos
}

// New construye el redactor a partir del manifiesto (§3.1: `allow` y `hash`).
// Validación estricta: un campo de CONTENIDO declarado en allow o hash se
// rechaza en la frontera (§6.2 NUNCA: el contenido jamás pasa, ni siquiera
// configurado). key es obligatoria: sin clave local no hay hash.
func New(allow []string, hash []string, key *Key) (*Redactor, error) {
	if key == nil {
		return nil, fmt.Errorf("redact: clave local requerida (§6.2: sin clave no hay hash local)")
	}
	for _, f := range allow {
		if IsContentField(f) {
			return nil, fmt.Errorf("redact: campo de contenido %q declarado en `allow` — el contenido JAMÁS pasa la frontera (§6.2)", f)
		}
	}
	for _, f := range hash {
		if IsContentField(f) {
			return nil, fmt.Errorf("redact: campo de contenido %q declarado en `hash` (§6.2)", f)
		}
	}
	r := &Redactor{key: key}
	r.allow, r.allowPrefixes = splitExactYPrefijos(allow)
	r.hash, r.hashPrefixes = splitExactYPrefijos(hash)
	return r, nil
}

// Key expone la clave local (para hash_key_id en meta, R8).
func (r *Redactor) Key() *Key { return r.key }

// Redact aplica las capas 1 y 3 sobre los campos extraídos (§6.2):
//   - campo en `hash` → se sustituye por su <campo>_hash (HMAC local; p. ej.
//     project_slug → project_hash: nunca la ruta/slug en claro, C4);
//   - campo en `allow` → pasa (tras el redactor de patrones, capa 3.ª);
//   - cualquier otro campo → descartado en la frontera, SIN logging (§6.2).
//
// Los campos anidados declarados con notación de punto (p. ej.
// "usage.input_tokens", §3.3) se resuelven bajando SOLO por el camino
// declarado: un mapa hermano no declarado muere en la frontera sin copiarse.
func (r *Redactor) Redact(fields map[string]any) map[string]any {
	out := make(map[string]any, len(fields))
	r.walkMap("", fields, out)
	return out
}

func (r *Redactor) walkMap(prefix string, m map[string]any, out map[string]any) {
	for k, v := range m {
		name := k
		if prefix != "" {
			name = prefix + "." + k
		}
		r.walk(name, v, out)
	}
}

func (r *Redactor) walk(name string, v any, out map[string]any) {
	if _, ok := r.hash[name]; ok {
		out[HashFieldName(name)] = r.hashValue(v)
		return
	}
	if _, ok := r.allow[name]; ok {
		out[name] = redactValue(v)
		return
	}
	if m, ok := v.(map[string]any); ok {
		_, esAllowPrefix := r.allowPrefixes[name]
		_, esHashPrefix := r.hashPrefixes[name]
		if esAllowPrefix || esHashPrefix {
			r.walkMap(name, m, out)
		}
		return
	}
	// capa 1: descarte en la frontera, sin logging de lo descartado (§6.2)
}

// hashValue convierte el valor del campo declarado en `hash` a su HMAC local.
func (r *Redactor) hashValue(v any) string {
	switch t := v.(type) {
	case string:
		return r.key.HMACProject(t)
	default:
		return r.key.HMACProject(fmt.Sprint(t))
	}
}

// HashFieldName nombra el campo hashificado (§6.2): project_slug →
// project_hash (el nombre que persisten agents.project_hash y attrs); el
// resto de campos hash lleva sufijo _hash.
func HashFieldName(field string) string {
	if field == "project_slug" {
		return "project_hash"
	}
	return field + "_hash"
}

// redactValue aplica el redactor de patrones (capa 3.ª, R4-like) sobre los
// strings que ya pasaron la allowlist: claves API, tokens Bearer, emails y
// rutas con nombre de usuario doméstico → [redacted].
func redactValue(v any) any {
	switch t := v.(type) {
	case string:
		return PatternRedact(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = redactValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = redactValue(e)
		}
		return out
	default:
		return v
	}
}

var patternRedactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Claves API: sk-… y mgf_… (§6.2 capa 3).
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{6,}\b`), "[redacted]"},
	{regexp.MustCompile(`\bmgf_[A-Za-z0-9_-]{6,}\b`), "[redacted]"},
	// Tokens Authorization: Bearer …
	{regexp.MustCompile(`\bBearer\s+[A-Za-z0-9._~+/=-]{8,}\b`), "Bearer [redacted]"},
	// Emails.
	{regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+\b`), "[redacted-email]"},
	// Rutas con nombre de usuario doméstico (§6.2): C:\Users\X\…, /Users/X/…,
	// /home/X/… — se conserva la forma de la ruta, se oculta el nombre.
	{regexp.MustCompile(`([A-Za-z]:\\[Uu]sers\\|\\[Uu]sers\\|/[Uu]sers/|/home/)([^\\/:*?"<>|\s]+)`), "$1[redacted-user]"},
}

// PatternRedact aplica el redactor de patrones (capa 3.ª de §6.2).
func PatternRedact(s string) string {
	for _, pr := range patternRedactions {
		s = pr.re.ReplaceAllString(s, pr.repl)
	}
	return s
}

// contentFields son los nombres de campo que por diseño son CONTENIDO de
// transcript (§6.2 NUNCA): jamás pueden declararse en allow/hash (New lo
// rechaza) y sirven como documentación ejecutable de la frontera. Incluye los
// NOMBRES DE CREDENCIAL: declararlos en allow/hash ni siquiera debe poder
// construirse (rechazo en New, §6.2), no basta con que la capa 3.ª los
// enmascare ni con que el canario los barra después.
var contentFields = map[string]struct{}{
	"api_key": {}, "args": {}, "arguments": {}, "authorization": {}, "body": {},
	"content": {}, "diff": {}, "key": {}, "message": {}, "messages": {},
	"output": {}, "outputs": {}, "password": {}, "prompt": {}, "prompts": {},
	"raw": {}, "response": {}, "responses": {}, "result": {}, "results": {},
	"secret": {}, "text": {}, "token": {}, "tool_input": {}, "tool_output": {},
	"tool_args": {}, "tool_results": {}, "transcript": {},
}

// IsContentField informa si un campo declarado es de CONTENIDO (§6.2 NUNCA).
// Matchea el segmento final (p. ej. "message.content" también es contenido).
func IsContentField(field string) bool {
	name := field
	if i := strings.LastIndexAny(field, "."); i >= 0 {
		name = field[i+1:]
	}
	_, ok := contentFields[strings.ToLower(name)]
	return ok
}
