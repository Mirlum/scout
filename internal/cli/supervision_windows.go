//go:build windows

// Supervisión en Windows (Encargo 6, req 4): la tarea programada DEL USUARIO
// que `install` ya crea (same name, default "agentwatch") — `service status`
// consulta si existe y si lleva RestartOnFailure (RestartCount +
// RestartInterval). La lectura es de la DEFINICIÓN de la tarea (XML de
// schtasks), sin tocar al daemon ni al Programador.
package cli

import (
	"fmt"
	"os/exec"
	"strings"
)

func supervisionProbe(taskName string) SupervisionInfo {
	if !taskExists(taskName) {
		return SupervisionInfo{Sondeada: true, Detail: fmt.Sprintf("sin tarea programada %q: sin arranque automático ni reinicio (corre `agentwatch install`)", taskName)}
	}
	xml, err := taskDefinitionXML(taskName)
	if err != nil {
		return SupervisionInfo{Installed: true, Detail: fmt.Sprintf("tarea %q presente (la definición no se pudo leer: %v)", taskName, err)}
	}
	count, interval, _ := parseRestartOnFailureXML(xml)
	rep := parseRepetitionIntervalXML(xml)
	switch {
	case rep == "" && count == "":
		return SupervisionInfo{Installed: true, Detail: fmt.Sprintf("tarea %q SIN reinicio automático: reinstala con `agentwatch install` para que el daemon se relanze solo", taskName)}
	case rep != "":
		detail := fmt.Sprintf("tarea %q con reinicio automático: repaso cada %s que relanza al daemon muerto", taskName, rep)
		if count != "" {
			detail += fmt.Sprintf(" (+ RestartOnFailure %s reintento(s) cada %s para fallos de arranque)", count, interval)
		}
		return SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: detail}
	default:
		return SupervisionInfo{Sondeada: true, Installed: true, Restart: true,
			Detail: fmt.Sprintf("tarea %q con reinicio automático a medias: RestartOnFailure %s×%s (solo cubre fallos de arranque — reinstala con `agentwatch install` para el repaso por repetición)", taskName, count, interval)}
	}
}

// taskDefinitionXML pide la definición de la tarea como XML y la decodifica
// (argv-lista; jamás interpolación de shell, §2.1.2).
func taskDefinitionXML(taskName string) (string, error) {
	out, err := exec.Command("schtasks", "/Query", "/TN", taskName, "/XML").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, truncate(strings.TrimSpace(string(out)), 160))
	}
	return decodeTaskXML(out), nil
}

// parseRestartOnFailureXML extrae RestartCount/RestartInterval del XML de la
// tarea (función PURA, testeable): <RestartOnFailure><Interval>PT1M</Interval>
// <Count>3</Count></RestartOnFailure>.
func parseRestartOnFailureXML(xml string) (count, interval string, ok bool) {
	const tag = "<RestartOnFailure>"
	i := strings.Index(xml, tag)
	if i < 0 {
		return "", "", false
	}
	block := xml[i+len(tag):]
	if j := strings.Index(block, "</RestartOnFailure>"); j >= 0 {
		block = block[:j]
	}
	count = xmlFirstValue(block, "<Count>")
	interval = xmlFirstValue(block, "<Interval>")
	if count == "" || count == "0" {
		return "", "", false
	}
	return count, interval, true
}

// xmlFirstValue devuelve el texto dentro de <tag>…</tag> ("" si falta).
func xmlFirstValue(block, tag string) string {
	i := strings.Index(block, tag)
	if i < 0 {
		return ""
	}
	rest := block[i+len(tag):]
	j := strings.Index(rest, "</"+strings.Trim(tag, "<>")+">")
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:j])
}
