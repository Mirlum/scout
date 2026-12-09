// Tests del almacén POR FILAS del estado de dedup (§5 v1.5 — Encargo
// re-acotado 5): escritura por lote (dif), consolidación EN SQL de fuentes
// dormidas (totales EXACTOS) y poda por retención.
package store

import (
	"context"
	"fmt"
	"sort"
	"testing"
)

func dedupLot(fuente string, ids map[string][2]int64, nextOrd int64) DedupLot {
	lot := DedupLot{Meta: DedupSourceRow{
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000,
		NextOrd: nextOrd, UpdatedAt: 3000,
	}}
	ord := int64(0)
	// Ords sobre CLAVES ORDENADAS: asignar ord iterando el map hacía que el
	// FIFO del lote dependiera del orden aleatorio de Go (test flaky ~13 %).
	claves := make([]string, 0, len(ids))
	for id := range ids {
		claves = append(claves, id)
	}
	sort.Strings(claves)
	for _, id := range claves {
		uv := ids[id]
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Fuente: fuente, ID: id,
			InputTokens: uv[0], OutputTokens: uv[1], Ord: ord,
		})
		ord++
	}
	return lot
}

// TestDedupRoundTripPorFilas: el lote (dif) persiste y la carga por fuente
// reconstruye el estado (meta + filas ordenadas por ord = FIFO).
func TestDedupRoundTripPorFilas(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	if err := s.WriteDedupSources([]DedupLot{dedupLot("f1", map[string][2]int64{
		"msg_1": {10, 4}, "msg_2": {7, 0},
	}, 2)}); err != nil {
		t.Fatal(err)
	}
	meta, rows, ok, err := s.LoadDedupSource("f1")
	if err != nil || !ok {
		t.Fatalf("LoadDedupSource: ok=%v err=%v", ok, err)
	}
	if meta.NextOrd != 2 || meta.FirstSeenMS != 1000 {
		t.Fatalf("meta = %+v", meta)
	}
	if len(rows) != 2 || rows[0].ID != "msg_1" || rows[1].ID != "msg_2" {
		t.Fatalf("filas ordenadas por ord = %+v, want [msg_1 msg_2] (frente del FIFO)", rows)
	}
	// Dif incremental: un id cambia (último valor gana) y otro se evicta.
	lot := dedupLot("f1", map[string][2]int64{"msg_2": {70, 7}}, 3)
	lot.Upserts[0].Ord = 2 // el tocado sale al final del FIFO
	lot.Deletes = []string{"msg_1"}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	_, rows, _, err = s.LoadDedupSource("f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "msg_2" || rows[0].InputTokens != 70 || rows[0].Ord != 2 {
		t.Fatalf("tras la dif = %+v, want [msg_2 70/7 ord=2]", rows)
	}
	if n, err := s.CountDedupRows(ctx); err != nil || n != 1 {
		t.Fatalf("CountDedupRows = %d (err %v), want 1", n, err)
	}
	// Forget: la fuente COMPLETA desaparece (sin huérfanos).
	if err := s.DeleteDedupSource("f1"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.LoadDedupSource("f1"); ok {
		t.Fatal("la fuente sobrevivió al Forget (huérfanos en dedup_state)")
	}
}

// TestDedupConsolidacionEnSQL: la consolidación EN SQL de una fuente
// dormida suma el frente del FIFO en '__consolidated__' (totales EXACTOS,
// asociativa) y lo re-coloca al final del FIFO (ord = next_ord).
func TestDedupConsolidacionEnSQL(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	ids := map[string][2]int64{}
	for i := 0; i < 10; i++ {
		ids[mapKey(i)] = [2]int64{10, 5}
	}
	if err := s.WriteDedupSources([]DedupLot{dedupLot("f1", ids, 10)}); err != nil {
		t.Fatal(err)
	}
	ev, err := s.ConsolidateDedupSource(ctx, "f1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if ev != 6 {
		t.Fatalf("evictadas = %d, want 6 (10 → objetivo 4)", ev)
	}
	_, rows, _, err := s.LoadDedupSource("f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("filas tras consolidar = %d, want 5 (4 reales + el consolidado, igual que el camino en memoria)", len(rows))
	}
	var acc DedupUsageRow
	for _, r := range rows {
		acc.InputTokens += r.InputTokens
		acc.OutputTokens += r.OutputTokens
	}
	if acc.InputTokens != 100 || acc.OutputTokens != 50 {
		t.Fatalf("totales tras consolidación SQL = %d/%d, want 100/50 (NADA se pierde)", acc.InputTokens, acc.OutputTokens)
	}
	// El consolidado es la ÚLTIMA fila (ord = next_ord 10; next_ord 11).
	if rows[len(rows)-1].ID != "__consolidated__" || rows[len(rows)-1].Ord != 10 {
		t.Fatalf("el consolidado no salió al final del FIFO: %+v", rows[len(rows)-1])
	}
	meta, _, _, _ := s.LoadDedupSource("f1")
	if meta.NextOrd != 11 {
		t.Fatalf("next_ord = %d, want 11 (secuencia FIFO adelantada)", meta.NextOrd)
	}
	// Consolidar de nuevo con el MISMO objetivo: evicta UNA más (5 filas >
	// objetivo 4, igual que el camino en memoria) y los totales siguen
	// exactos (idempotente en el total).
	if ev, _ := s.ConsolidateDedupSource(ctx, "f1", 4); ev != 1 {
		t.Fatalf("segunda consolidación evictó %d, want 1 (5 filas > objetivo 4)", ev)
	}
	if _, rows, _, _ := s.LoadDedupSource("f1"); len(rows) != 4 {
		t.Fatalf("filas tras la segunda consolidación = %d, want 4 (3 reales + consolidado)", len(rows))
	}
}

// TestDedupConsolidacionConConsolidadoAlFrente cubre la regresión B3: el
// consolidado puede quedar al FRENTE del FIFO (estado legado/dañado o, antes
// del fix de cargar, con ord=0). El SELECT del frente debe EXCLUIRLO — si lo
// selecciona, el DELETE posterior borra la fila que guarda los totales y la
// fuente dormida pierde su acumulado. Tras consolidar: totales EXACTOS y
// exactamente `objetivo` filas (el consolidado es UNA de ellas y sale al
// final del FIFO).
func TestDedupConsolidacionConConsolidadoAlFrente(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const fuente = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 7, UpdatedAt: 3000,
	}}
	// Consolidado al frente (ord 0) con el acumulado histórico de la fuente.
	lot.Upserts = append(lot.Upserts, DedupUsageRow{
		Fuente: fuente, ID: "__consolidated__",
		InputTokens: 50, OutputTokens: 25, Ord: 0,
	})
	for i := 0; i < 6; i++ {
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Fuente: fuente, ID: fmt.Sprintf("msg_%d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i + 1),
		})
	}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	antes := sumaUsageEnSQL(t, s, fuente)
	if antes != [2]int64{110, 55} {
		t.Fatalf("totales ANTES = %v, want [110 55]", antes)
	}

	ev, err := s.ConsolidateDedupSource(ctx, fuente, 4)
	if err != nil {
		t.Fatal(err)
	}
	if ev != 3 {
		t.Fatalf("evictadas = %d, want 3 (7 filas → objetivo 4, sin tocar el consolidado)", ev)
	}
	_, rows, _, err := s.LoadDedupSource(fuente)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("filas tras consolidar = %d, want 4 (el consolidado es UNA fila del objetivo)", len(rows))
	}
	if despues := sumaUsageEnSQL(t, s, fuente); despues != antes {
		t.Fatalf("totales DESPUÉS = %v, want %v (el consolidado al frente NO se pierde)", despues, antes)
	}
	if rows[len(rows)-1].ID != "__consolidated__" {
		t.Fatalf("el consolidado no quedó al final del FIFO: %+v", rows)
	}
}

// TestDedupConsolidacionObjetivoCeroSoloConsolidado cubre m6: con objetivo 0
// y SOLO la fila consolidada no hay nada real que evictar. El retorno debe
// reflejar lo borrado (0), no el déficit teórico total-objetivo (1): el cap
// global usa el retorno para descontar filas liberadas.
func TestDedupConsolidacionObjetivoCeroSoloConsolidado(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const fuente = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 5, UpdatedAt: 3000,
	}}
	lot.Upserts = append(lot.Upserts, DedupUsageRow{
		Fuente: fuente, ID: "__consolidated__", InputTokens: 30, OutputTokens: 15, Ord: 0,
	})
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	antes := sumaUsageEnSQL(t, s, fuente)
	ev, err := s.ConsolidateDedupSource(ctx, fuente, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev != 0 {
		t.Fatalf("evictadas = %d, want 0 (solo el consolidado, nada borrado)", ev)
	}
	if despues := sumaUsageEnSQL(t, s, fuente); despues != antes {
		t.Fatalf("totales = %v, want %v (el consolidado no se toca)", despues, antes)
	}
	meta, rows, _, err := s.LoadDedupSource(fuente)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "__consolidated__" {
		t.Fatalf("filas = %+v, want solo el consolidado", rows)
	}
	if meta.NextOrd != 5 {
		t.Fatalf("next_ord = %d, want 5 (sin evicción no se adelanta)", meta.NextOrd)
	}
}

// TestDedupConsolidacionSaneaNextOrdDanado cubre m10: si next_ord viene
// dañado (≤ ords vivos), el consolidado debe nacer en max(MAX(ord)+1,
// next_ord) — no reutilizar un ord existente (duplicaría el FIFO).
func TestDedupConsolidacionSaneaNextOrdDanado(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	const fuente = "f1"
	lot := DedupLot{Meta: DedupSourceRow{
		// Corrupto a propósito: los ords vivos llegan a 4.
		Fuente: fuente, FirstSeenMS: 1000, LastSeenMS: 2000, NextOrd: 2, UpdatedAt: 3000,
	}}
	for i := 0; i < 5; i++ {
		lot.Upserts = append(lot.Upserts, DedupUsageRow{
			Fuente: fuente, ID: fmt.Sprintf("msg_%d", i),
			InputTokens: 10, OutputTokens: 5, Ord: int64(i),
		})
	}
	if err := s.WriteDedupSources([]DedupLot{lot}); err != nil {
		t.Fatal(err)
	}
	ev, err := s.ConsolidateDedupSource(ctx, fuente, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ev != 2 {
		t.Fatalf("evictadas = %d, want 2 (5 → objetivo 3)", ev)
	}
	meta, rows, _, err := s.LoadDedupSource(fuente)
	if err != nil {
		t.Fatal(err)
	}
	ords := map[int64]bool{}
	var ordConsolidado int64 = -1
	for _, r := range rows {
		if ords[r.Ord] {
			t.Fatalf("ord duplicado %d tras consolidar (next_ord dañado): %+v", r.Ord, rows)
		}
		ords[r.Ord] = true
		if r.ID == "__consolidated__" {
			ordConsolidado = r.Ord
		}
	}
	if ordConsolidado != 5 {
		t.Fatalf("ord del consolidado = %d, want 5 (max(MAX(ord)+1, next_ord dañado))", ordConsolidado)
	}
	if meta.NextOrd != 6 {
		t.Fatalf("next_ord = %d, want 6", meta.NextOrd)
	}
}

// sumaUsageEnSQL suma los totales de una fuente EN EL ALMACÉN (la verdad que
// vería el cap global sobre una fuente dormida).
func sumaUsageEnSQL(t *testing.T, s *Store, fuente string) [2]int64 {
	t.Helper()
	var in, out int64
	if err := s.DB().QueryRow(`SELECT COALESCE(sum(input_tokens),0), COALESCE(sum(output_tokens),0)
		FROM dedup_state WHERE fuente = ?`, fuente).Scan(&in, &out); err != nil {
		t.Fatal(err)
	}
	return [2]int64{in, out}
}

// TestDedupPodaPorRetencion: fuentes sin toque desde el cutoff se podan
// (Compact §6.1): el acumulado ya vive en las samples.
func TestDedupPodaPorRetencion(t *testing.T) {
	s := openWriter(t)
	lots := []DedupLot{
		dedupLot("viva", map[string][2]int64{"m1": {1, 1}}, 1),   // updated_at 3000
		dedupLot("muerta", map[string][2]int64{"m2": {2, 2}}, 1), // updated_at 3000
	}
	lots[0].Meta.UpdatedAt = 9_000_000_000
	lots[1].Meta.UpdatedAt = 1_000
	if err := s.WriteDedupSources(lots); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneDedupStale(tx, 5_000_000_000)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// 1 fila de uso + 1 fila-meta de la muerta.
	if n != 2 {
		t.Fatalf("podadas = %d filas, want 2 (uso + meta de la fuente muerta)", n)
	}
	if _, _, ok, _ := s.LoadDedupSource("viva"); !ok {
		t.Fatal("la fuente VIVA fue podada (updated_at fresco)")
	}
	if _, _, ok, _ := s.LoadDedupSource("muerta"); ok {
		t.Fatal("la fuente muerta sobrevivió a la poda (huérfanos por retención)")
	}
}

func mapKey(i int) string {
	return "msg_" + string(rune('a'+i))
}
