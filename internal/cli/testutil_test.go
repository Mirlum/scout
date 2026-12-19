package cli

// Helpers compartidos de los tests de la CLI (paso 5).

import "time"

// timeNowMS: now in epoch ms (the design's epoch-ms, O7).
func timeNowMS() int64 { return time.Now().UnixMilli() }
