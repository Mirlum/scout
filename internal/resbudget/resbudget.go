package resbudget

// Medición del presupuesto de recursos (§9.4, R9, paso 6 §12):
//
//   - RSS y CPU con gopsutil v4, en las tres plataformas (Windows:
//     GetProcessMemoryInfo/Toolhelp32 vía gopsutil; macOS: ru_maxrss/sysctl;
//     Linux: /proc). Sin cgo. Sampler mide el PROPIO proceso (doctor, §7);
//     ChildSampler mide un SUBPROCESO — el TestResourceBudget mide el
//     BINARIO REAL `agentwatch` (child) porque el presupuesto del diseño es
//     del daemon, no del binario de test que lo invoca.
//   - Aserción DUAL (R9): el margen RELATIVO contra una línea base medida en
//     el MISMO runner (el mismo binario real sobre un árbol MINIMAL —
//     comparable en forma; el árbol vacío del §9.4 se registra como
//     referencia) es la aserción primaria; los capes ABSOLUTOS configurables
//     son la red de seguridad que impide que una línea base débil oculte una
//     regresión (R9). Hay DOS capes de RSS con nombre distinto (T4): el
//     residente `rss_max_mb` (50 MB, intacto) y el propio del one-shot en
//     frío `rss_once_max_mb` (46 MB, fijado con el pico medido a escala
//     completa); CPU < 1 % reposo / < 2 % tormenta.
//   - Los capes y el margen viven en config (resbudget.*, §7) y se pueden
//     pisar por env para iterar: NUNCA hardcoded en el test.
//
// El test de escenarios (TestResourceBudget) vive en resbudget_test.go; este
// archivo es la librería de medición sin dependencia de testing.

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// Caps son los capes absolutos (red de seguridad) y el margen relativo
// (aserción primaria) del presupuesto (§9.4, R9). Los defaults del diseño
// viven en internal/config (ResbudgetConfig); env los puede pisar.
type Caps struct {
	RSSMaxMB float64 // RSS pico RESIDENTE < 50 MB (resbudget.rss_max_mb; intacto)
	// RSSOnceMaxMB: cap PROPIO del one-shot en frío (resbudget.rss_once_max_mb,
	// §9.4/T4) — un proceso que escanea el árbol completo una vez y muere. Se
	// fijó con el pico MEDIDO a escala completa + ~7 % de margen; separado del
	// residente para no diluir su red de seguridad.
	RSSOnceMaxMB    float64
	CPUIdlePercent  float64 // CPU < 1 % de un núcleo en reposo (resbudget.cpu_idle_percent)
	CPUStormPercent float64 // CPU < 2 % bajo tormenta de eventos (resbudget.cpu_storm_percent)
	RSSMargin       float64 // margen relativo contra línea base (resbudget.rss_margin, default 1.25)
	// CPUMarginPoints: margen ADITIVO de CPU en puntos porcentuales sobre la
	// línea base del mismo runner ("CPU promedio ≤ base + margen", §9.4;
	// resbudget.cpu_margin_points, default 0.5). El chequeo relativo de CPU
	// solo aplica si la base es significativa (≥ CPUBaseWeakPercent):
	// una base casi nula haría el margen relativo ruidoso — el cap absoluto
	// es quien cubre ese caso (R9).
	CPUMarginPoints    float64
	CPUBaseWeakPercent float64 // base de CPU bajo la cual el relativo se salta (R9)
}

// envOverride aplica un override de env sobre un valor si está definido y
// parseable (una env basura se ignora con aviso del caller; los caps reales
// viven en config).
func envOverride(name string, current float64) (float64, bool) {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return current, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v <= 0 {
		return current, false
	}
	return v, true
}

// CapsFromEnv devuelve los caps con overrides de env (iteración local y
// ajuste por runner sin recompilar; la fuente primaria sigue siendo config).
func CapsFromEnv(base Caps) (Caps, []string) {
	out := base
	var applied []string
	type pair struct {
		name string
		dst  *float64
	}
	for _, p := range []pair{
		{"AGENTWATCH_RSS_CAP_MB", &out.RSSMaxMB},
		{"AGENTWATCH_RSS_ONCE_CAP_MB", &out.RSSOnceMaxMB},
		{"AGENTWATCH_CPU_REST_CAP", &out.CPUIdlePercent},
		{"AGENTWATCH_CPU_STORM_CAP", &out.CPUStormPercent},
		{"AGENTWATCH_RSS_MARGIN", &out.RSSMargin},
		{"AGENTWATCH_CPU_MARGIN_PTS", &out.CPUMarginPoints},
	} {
		if v, changed := envOverride(p.name, *p.dst); changed {
			*p.dst = v
			applied = append(applied, fmt.Sprintf("%s=%.2f", p.name, v))
		}
	}
	return out, applied
}

// ---------------------------------------------------------------------------
// Sampler: RSS pico del proceso propio (+ opción de incluir hijos en CPU).

// Sampler muestrea el RSS y la CPU del PROPIO proceso (Windows:
// GetProcessMemoryInfo vía gopsutil; macOS: ru_maxrss; Linux: VmHWM/VmRSS de
// /proc) — lo que doctor (§7) reporta como presupuesto de recursos. El peak
// se acumula entre Start y Stop; ResetPeak lo re-ancla al RSS actual. Para
// medir el BINARIO REAL como subproceso (TestResourceBudget) usa ChildSampler.
type Sampler struct {
	p *process.Process

	mu   sync.Mutex
	peak float64 // MB del proceso propio

	stop     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

// NewSampler construye el sampler del proceso propio.
func NewSampler() (*Sampler, error) {
	p, err := process.NewProcess(int32(os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("resbudget: proceso propio: %w", err)
	}
	return &Sampler{
		p:       p,
		stop:    make(chan struct{}),
		stopped: make(chan struct{}),
	}, nil
}

// RSSMB lee el RSS actual del proceso propio en MB.
func (s *Sampler) RSSMB() (float64, error) {
	mem, err := s.p.MemoryInfo()
	if err != nil {
		return 0, fmt.Errorf("resbudget: MemoryInfo: %w", err)
	}
	return float64(mem.RSS) / (1 << 20), nil
}

// Start lanza el muestreo de RSS pico cada interval (goroutine interna).
func (s *Sampler) Start(interval time.Duration) {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	go func() {
		defer close(s.stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				if rss, err := s.RSSMB(); err == nil {
					s.mu.Lock()
					if rss > s.peak {
						s.peak = rss
					}
					s.mu.Unlock()
				}
			}
		}
	}()
}

// PeakRSSMB devuelve el máximo RSS observado desde el arranque/último reset.
func (s *Sampler) PeakRSSMB() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// ResetPeak re-ancla el peak al RSS actual (para aislar el peak de UN
// escenario). También hace una lectura inmediata para no depender del tick.
func (s *Sampler) ResetPeak() {
	if rss, err := s.RSSMB(); err == nil {
		s.mu.Lock()
		s.peak = rss
		s.mu.Unlock()
	}
}

// Stop detiene el muestreo (idempotente).
func (s *Sampler) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.stopped
}

// ---------------------------------------------------------------------------
// ChildSampler: medición de un SUBPROCESO (el binario real de agentwatch).

// ChildSampler mide RSS pico y CPU acumulada de UN proceso hijo (el binario
// real `agentwatch`, p. ej. `watch --once` o el daemon residente): el
// presupuesto §9.4 es del daemon, no del binario de test que lo invoca.
type ChildSampler struct {
	p        *process.Process
	interval time.Duration

	mu      sync.Mutex
	peak    float64 // MB del hijo (RSS)
	accCPU  float64 // segundos de CPU acumulados por deltas observados
	cpuPrev float64
	wall0   time.Time

	stop    chan struct{}
	stopped chan struct{}
}

// NewChildSampler se ancla a un pid vivo.
func NewChildSampler(pid int) (*ChildSampler, error) {
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return nil, fmt.Errorf("resbudget: hijo pid %d: %w", pid, err)
	}
	return &ChildSampler{p: p, stop: make(chan struct{}), stopped: make(chan struct{})}, nil
}

// Start lanza el muestreo (RSS pico + CPU por deltas de Times) hasta Stop o
// muerte del hijo (las lecturas fallidas tras la salida se ignoran: el
// residual de CPU del último intervalo es desprecable). UNA lectura
// inmediata: un hijo one-shot puede morir antes del primer tick.
func (c *ChildSampler) Start(interval time.Duration) {
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	c.interval = interval
	c.mu.Lock()
	c.wall0 = time.Now()
	// Lecturas inmediatas (10 ms × 3): un hijo one-shot puede morir antes
	// del primer tick y dejar peak=0.
	for i := 0; i < 3; i++ {
		if mem, err := c.p.MemoryInfo(); err == nil {
			if rss := float64(mem.RSS) / (1 << 20); rss > c.peak {
				c.peak = rss
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if tt, terr := c.p.Times(); terr == nil {
		c.cpuPrev = tt.Total()
	}
	c.mu.Unlock()
	go func() {
		defer close(c.stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-t.C:
				c.mu.Lock()
				if mem, err := c.p.MemoryInfo(); err == nil {
					if rss := float64(mem.RSS) / (1 << 20); rss > c.peak {
						c.peak = rss
					}
				}
				if tt, err := c.p.Times(); err == nil {
					if d := tt.Total() - c.cpuPrev; d > 0 {
						c.accCPU += d
					}
					c.cpuPrev = tt.Total()
				}
				c.mu.Unlock()
			}
		}
	}()
}

// PeakRSSMB: RSS máximo observado del hijo.
func (c *ChildSampler) PeakRSSMB() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

// RSSMB lee el RSS actual del hijo (debe estar vivo).
func (c *ChildSampler) RSSMB() (float64, error) {
	mem, err := c.p.MemoryInfo()
	if err != nil {
		return 0, fmt.Errorf("resbudget: MemoryInfo del hijo: %w", err)
	}
	return float64(mem.RSS) / (1 << 20), nil
}

// CPUAverage devuelve el promedio de CPU % de un núcleo del hijo desde Start
// (Δ CPU acumulado por deltas / segundos de pared × 100).
func (c *ChildSampler) CPUAverage() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := time.Since(c.wall0).Seconds()
	if wall <= 0 {
		return 0
	}
	return c.accCPU / wall * 100
}

// Stop detiene el muestreo (idempotente).
func (c *ChildSampler) Stop() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	<-c.stopped
}

// CPUMark es el inicio de una VENTANA de CPU del hijo (los escenarios de
// reposo/tormenta miden SOLO su ventana: el primer ciclo del residente es
// trabajo real y no debe inflar el reposo).
type CPUMark struct {
	cpu0  float64
	wall0 time.Time
	valid bool
}

// CPUMark toma la lectura de Times del hijo (vivo).
func (c *ChildSampler) CPUMark() (CPUMark, error) {
	t, err := c.p.Times()
	if err != nil {
		return CPUMark{}, fmt.Errorf("resbudget: Times del hijo: %w", err)
	}
	return CPUMark{cpu0: t.Total(), wall0: time.Now(), valid: true}, nil
}

// CPUWindowAvg devuelve el promedio de CPU % de un núcleo de la ventana desde
// el mark (Δ Times / Δ pared × 100). El hijo debe seguir vivo.
func (c *ChildSampler) CPUWindowAvg(m CPUMark) (float64, error) {
	if !m.valid {
		return 0, fmt.Errorf("resbudget: marca de CPU inválida")
	}
	t, err := c.p.Times()
	if err != nil {
		return 0, fmt.Errorf("resbudget: Times del hijo: %w", err)
	}
	wall := time.Since(m.wall0).Seconds()
	if wall <= 0 {
		return 0, fmt.Errorf("resbudget: ventana de CPU no positiva")
	}
	return (t.Total() - m.cpu0) / wall * 100, nil
}

// ---------------------------------------------------------------------------
// Aserción DUAL (§9.4, R9).

// Assertion es una medición a validar con aserción DUAL:
//   - PRIMARIA: margen relativo contra la línea base del MISMO runner
//     (medido ≤ Margin × Base) — solo si Base > 0 y Margin > 0;
//   - RED DE SEGURIDAD: cap absoluto (medido < Cap) — solo si Cap > 0.
//
// R9: una línea base débil puede ocultar una regresión → el cap absoluto
// SIEMPRE aplica; una base anómala (runner lento) no dispara falsos positivos
// del cap: BaseWeak lo marca y el fallo explica la política.
type Assertion struct {
	Scenario string  // p. ej. "escenario A: one-shot sobre árbol grande"
	Metric   string  // p. ej. "rss_peak_mb" | "cpu_avg_percent"
	Unit     string  // "MB" | "%"
	Measured float64 // valor medido
	Base     float64 // línea base del mismo runner (0 = no hay base)
	Margin   float64 // margen relativo MULTIPLICATIVO (0 = sin chequeo): ≤ Margin × Base
	// MarginPoints: margen ADITIVO en puntos (CPU §9.4: "≤ base + margen").
	// Solo uno de Margin/MarginPoints debe ser > 0 por aserción.
	MarginPoints float64
	Cap          float64 // cap absoluto (0 = sin cap)
	BaseWeak     bool    // R9: base demasiado débil para el chequeo relativo
}

// relativeExceeded evalúa el chequeo relativo (multiplicativo o aditivo).
func (a Assertion) relativeExceeded() (bool, float64) {
	if a.BaseWeak || a.Base <= 0 {
		return false, 0
	}
	if a.Margin > 0 {
		return a.Measured > a.Margin*a.Base, a.Margin * a.Base
	}
	if a.MarginPoints > 0 {
		return a.Measured > a.Base+a.MarginPoints, a.Base + a.MarginPoints
	}
	return false, 0
}

// Violations devuelve las aserciones rotas con salida ACCIONABLE: QUÉ
// presupuesto se rompió, cuánto se midió, cuál era la línea base y el cap, y
// qué clave de config/env ajusta la política (§9.4: el test falla explicando,
// no solo fallando).
func (a Assertion) Violations() []string {
	var out []string
	ctx := fmt.Sprintf("[%s / %s] medido %.2f %s", a.Scenario, a.Metric, a.Measured, a.Unit)
	if excedido, limite := a.relativeExceeded(); excedido {
		modo := fmt.Sprintf("× %.2f", a.Margin)
		if a.MarginPoints > 0 {
			modo = fmt.Sprintf("+ %.2f", a.MarginPoints)
		}
		out = append(out, fmt.Sprintf(
			"%s — margen RELATIVO EXCEDIDO (R9): %.2f %s > base %.2f %s %s = %.2f %s. "+
				"Línea base del mismo runner; política: config resbudget.* (env AGENTWATCH_RSS_MARGIN|AGENTWATCH_CPU_MARGIN_PTS)",
			ctx, a.Measured, a.Unit, a.Base, a.Unit, modo, limite, a.Unit))
	}
	if a.Cap > 0 && a.Measured >= a.Cap {
		out = append(out, fmt.Sprintf(
			"%s — CAP ABSOLUTO EXCEDIDO (red de seguridad, R9): %.2f %s >= %.2f %s. "+
				"Política: config resbudget.* / env AGENTWATCH_RSS_CAP_MB|AGENTWATCH_CPU_REST_CAP|AGENTWATCH_CPU_STORM_CAP",
			ctx, a.Measured, a.Unit, a.Cap, a.Unit))
	}
	if len(out) == 0 && a.Base > 0 {
		out = append(out, fmt.Sprintf("%s — OK (base %.2f %s, cap %.2f %s)",
			ctx, a.Base, a.Unit, a.Cap, a.Unit))
	}
	return out
}

// Violated informa si alguna aserción está rota.
func (a Assertion) Violated() bool {
	if excedido, _ := a.relativeExceeded(); excedido {
		return true
	}
	return a.Cap > 0 && a.Measured >= a.Cap
}

// RSSTrend resume una secuencia de lecturas de RSS (corrida larga, §9.4:
// sin fuga — tendencia no creciente): primera, última y delta última-primera.
func RSSTrend(samples []float64) (first, last, deltaMB float64) {
	if len(samples) == 0 {
		return 0, 0, 0
	}
	first, last = samples[0], samples[len(samples)-1]
	return first, last, last - first
}

// PlatformString identifica el runner en el log de CI (R9: comparabilidad).
func PlatformString() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
