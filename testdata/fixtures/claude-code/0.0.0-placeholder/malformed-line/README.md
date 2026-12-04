# Carpeta placeholder: malformed-line (M1.3, §12 paso 3)

Transcript con una línea malformada que contiene un secreto sembrado y hace
fallar el parseo: aserción de que el secreto NO aparece en ningún log del
proceso — los errores de parser registran offset/hash de posición, jamás la
línea cruda (D1, §6.2). Cubre también líneas corruptas / campo faltante / entry
type desconocido → `unknown_lines` + muestras UNKNOWN, nunca crash ni pérdida
silenciosa de lo ya extraído (§9.2).
