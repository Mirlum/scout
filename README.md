# Scout

**Scout** es un observador local y de solo lectura de agentes de IA que corren en tu máquina: descubre sesiones de `claude-code`, `opencode`, `antigravity` y `codex` (`hermes` es un placeholder no implementado), sigue su actividad en disco (JSONL/SQLite/JSON) y reporta su estado. Funciona como un daemon por usuario + CLI, sin red (ni siquiera loopback) y sin requerir elevación de privilegios.

Los datos persistidos son métricas-only: las rutas de proyecto se hashean con una clave local y el contenido de las transcripciones se descarta.

Documentación de estado actual y handoff para el equipo de la central: [`docs/HANDOFF-CENTRAL.md`](docs/HANDOFF-CENTRAL.md) (solo funcionalidad implementada).

Acuerdo de interfaz y decisiones con el equipo de la central: [`docs/CENTRAL-ACUERDO.md`](docs/CENTRAL-ACUERDO.md). Plan de trabajo conjunto por fases: [`docs/CENTRAL-PLAN.md`](docs/CENTRAL-PLAN.md).

## Instalación

Scout se instala por **usuario** (sin elevación, sin servicio del sistema). El binario es el instalador.

### Requisitos previos

- Windows: PowerShell
- Linux/macOS: `make` y Go (para compilar desde fuente), o descarga el binario desde las [Releases](https://github.com/Mirlum/scout/releases)

### Windows (PowerShell)

```powershell
# Compilar (si compilas desde fuente)
.\scripts\build.ps1 build

# Instalar
.\bin\scout.exe install
```

`scout install` copia el binario a `%LOCALAPPDATA%\scout-bin\`, añade esa carpeta al PATH de usuario y crea el arranque automático con supervisión (el daemon se relanza solo si cae).

Después, cierra y reabre la terminal para que el PATH surta efecto:

```powershell
scout watch --once
scout status
```

### Linux

```sh
make build           # compila bin/scout
mkdir -p ~/.local/bin && cp bin/scout ~/.local/bin/
systemctl --user enable --now ~/.config/systemd/user/scout.service  # opcional, arranque automático
```

O instala manualmente: copia `bin/scout` a `~/.local/bin/` y añade esa carpeta a tu PATH.

### macOS

```sh
make build
cp bin/scout ~/.local/bin/
launchctl load ~/Library/LaunchAgents/com.scout.plist  # opcional, arranque automático
```

O instala manualmente: copia `bin/scout` a `~/.local/bin/` y añade esa carpeta a tu PATH.

## Uso

### Comandos

| Comando | Qué hace |
|---------|----------|
| `scout install` | Instala por usuario: binario, PATH y arranque automático con supervisión |
| `scout uninstall` | Revierte la instalación (conserva datos por defecto) |
| `scout watch --once` | Ejecuta un único ciclo de descubrimiento y extracción (ideal para probar) |
| `scout watch` | Daemon residente: refresca el estado continuamente |
| `scout status` | Muestra el estado de los agentes detectados (`OK`/`WARNING`/`CRITICAL`/`UNKNOWN`) |
| `scout status --json` | Salida JSON para scripts |
| `scout doctor` | Chequeos de salud del sistema y configuración |
| `scout export` | Volcado del histórico a JSONL o CSV |

### Ejemplos

```powershell
scout status                         # tabla en pantalla
scout status --json                  # salida JSON
scout status --live                  # vista en vivo, refresca cada 2s
scout watch --once                   # un solo escaneo y sale
scout doctor                         # chequeos de salud
scout export --json --since 24h      # histórico de las últimas 24h
scout uninstall                      # desinstalar (conserva datos)
```

## Dónde viven los datos

Scout crea su carpeta de datos en la primera escritura:

| OS | Datadir | Config |
|---------|---------|--------|
| Windows | `%LOCALAPPDATA%\scout` | `%USERPROFILE%\.config\scout` |
| Linux | `~/.local/share/scout` | `~/.config/scout` |
| macOS | `~/Library/Application Support/scout` | `~/.config/scout` |

El archivo `scout.toml` en el config dir es opcional. Si no existe, se usan los valores por defecto.

## Desinstalar

```powershell
scout uninstall
```

Esto detiene el daemon, quita el arranque automático, elimina el binario copiado y su carpeta, y quita la entrada del PATH de usuario. **Los datos se conservan por defecto** (incluida `hash.key`). Si también quieres borrar los datos, usa `--purge-data`:

```powershell
scout uninstall --purge-data --yes
```

**Advertencia:** borrar `hash.key` rompe la correlación de identificadores de proyecto de forma irreversible.

## Licencia

MIT. Copyright Mirlum Tools.
