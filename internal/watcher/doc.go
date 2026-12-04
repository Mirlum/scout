// Package watcher vigila DIRECTORIOS con fsnotify (nunca archivos individuales:
// D9) con hot set y límites de descriptores (§2.5: sin FSEvents; kqueue abre un
// descriptor por archivo en macOS), más reconciliación lenta como red de
// seguridad (D2). Scaffold: stub.
package watcher
