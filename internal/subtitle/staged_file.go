package subtitle

import (
	"os"
	"path/filepath"
	"unicode/utf8"
)

const (
	maxFileNameBytes   = 255
	createTempPrefix   = len("4294967295-")
	maxStagedNameBytes = maxFileNameBytes - createTempPrefix
)

func createStagedFile(dir, name string) (*os.File, error) {
	return os.CreateTemp(dir, "*-"+capFileName(name, maxStagedNameBytes))
}

func capFileName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) >= limit {
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	cut := limit - len(ext)
	for cut > 0 && !utf8.RuneStart(stem[cut]) {
		cut--
	}
	return stem[:cut] + ext
}
