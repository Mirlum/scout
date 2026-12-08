// Supervisión del daemon (Encargo 6, req 4): `install` la INSTALA (la tarea
// programada / unidad systemd --user / LaunchAgent existentes ganan reinicio
// automático al fallar — NADA se duplica: no hay comandos `service install`/
// `service uninstall`), y `service status` la CONSULTA junto al estado del
// daemon. doctor también la reporta (check nuevo). El estado depende del
// mecanismo de cada OS:
//
//   - Windows: la tarea programada existe Y lleva RestartOnFailure
//     (RestartCount + RestartInterval — si el daemon muere, el Programador
//     lo relanza).
//   - Linux: la unidad systemd --user existe Y declara Restart=on-failure.
//   - macOS: el LaunchAgent existe Y declara KeepAlive (semántica de
//     reinicio al fallar: SuccessfulExit=false — se relanza solo si el
//     daemon terminó con exit ≠ 0).
//
// La EJECUCIÓN real de systemctl/launchctl queda [A VERIFICAR por CI] (igual
// que install); Windows se verifica en el host (test del ciclo de reinicio).
package cli

// SupervisionInfo es el estado sondeado de la supervisión (install la crea;
// service status/doctor la consultan).
type SupervisionInfo struct {
	Sondeada  bool   `json:"sondeada"` // se pudo sondear el mecanismo del OS
	Installed bool   `json:"installed"`
	Restart   bool   `json:"restart_on_failure"`
	Detail    string `json:"detail"`
	Err       string `json:"error,omitempty"` // el sondeo NO fue concluyente
}

// agentwatchTaskName es el nombre default de la tarea en Windows (el mismo
// que install/uninstall usan por defecto; el flag --task-name oculto solo
// existe para tests). En POSIX la unidad/plist tienen ruta fija.
const agentwatchTaskName = "agentwatch"

// Header es el texto de la cabecera de status (Encargo 6, req 5): dice si hay
// supervisión instalada y si el daemon se relanza solo.
func (s *SupervisionInfo) Header() string {
	switch {
	case s == nil:
		return "" // no sondeada: la cabecera no dice nada (honesto)
	case s.Err != "":
		return "desconocida (" + s.Err + ")"
	case s.Installed && s.Restart:
		return "instalada (reinicio automático)"
	case s.Installed:
		return "instalada SIN reinicio automático — reinstala con `agentwatch install`"
	default:
		return "no instalada (corre `agentwatch install`)"
	}
}

// sondearSupervision consulta el mecanismo del OS (tarea/unidad/plist) y si
// declara reinicio automático. Jamás modifica nada: solo lectura. El nombre
// default es el mismo que install/uninstall usan (agentwatchTaskName en
// Windows; ruta fija de la unidad/plist en POSIX); los tests inyectan el
// nombre de la tarea de test.
func sondearSupervision() *SupervisionInfo {
	s := supervisionProbe(agentwatchTaskName)
	return &s
}

// supervisionProbe lo implementa cada OS (supervision_windows.go,
// supervision_posix.go): taskName selecciona la tarea a sondear (POSIX lo
// ignora: la unidad/plist tienen ruta fija).
