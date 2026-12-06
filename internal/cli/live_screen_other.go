//go:build !windows

package cli

import "os"

// POSIX (Linux/macOS): no hay modo de consola por API que guardar — los
// terminales procesan VT de forma nativa y la restauración es por secuencias
// (liveScreen.restore: cursor visible + buffer primario). La CI de mac/linux
// cubre el comportamiento del --live en esas plataformas (§9.3).

func saveConsoleMode(*os.File) (uint32, bool) { return 0, false }

func restoreConsoleMode(*os.File, uint32) bool { return true }
