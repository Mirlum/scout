package cli

// Helpers compartidos de los tests de la CLI (paso 5).

import "time"

// timeNowMS: epoch ms del ahora (epoch-ms del diseño, O7).
func timeNowMS() int64 { return time.Now().UnixMilli() }
