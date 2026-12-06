package analysis

import (
	"archive/zip"
	"bytes"
	"os"
	"strings"
	"testing"
)

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	for name, content := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestInspect(t *testing.T) {
	tests := []struct {
		name, filename string
		data           []byte
		success        bool
	}{
		{"исходник", "main.go", []byte("package main\nfunc main() {}"), true},
		{"ошибка синтаксиса", "main.go", []byte("package main\nfunc main( {"), false},
		{"библиотека без точки входа", "library.go", []byte("package library\nfunc Add() {}"), false},
		{"параметры main", "main.go", []byte("package main\nfunc main(x int) {}"), false},
		{"обобщённая main", "main.go", []byte("package main\nfunc main[T any]() {}"), false},
		{"пустой файл", "main.go", nil, false},
		{"неподдерживаемый формат", "main.txt", []byte("package main\nfunc main() {}"), false},
		{"исходник больше лимита", "main.go", bytes.Repeat([]byte(" "), maxSourceSize+1), false},
		{"повреждённый архив", "project.zip", []byte("broken"), false},
		{"проект", "project.zip", archive(t, map[string]string{"go.mod": "module homework\n", "main.go": "package main\nfunc main() {}"}), true},
		{"папка-обёртка", "project.zip", archive(t, map[string]string{"homework/go.mod": "module homework\n", "homework/cmd/app/main.go": "package main\nfunc main() {}"}), true},
		{"нет модуля", "project.zip", archive(t, map[string]string{"main.go": "package main\nfunc main() {}"}), false},
		{"пустая директива модуля", "project.zip", archive(t, map[string]string{"go.mod": "module\n", "main.go": "package main\nfunc main() {}"}), false},
		{"только README", "project.zip", archive(t, map[string]string{"README.md": "Моя работа"}), false},
		{"разные пакеты", "project.zip", archive(t, map[string]string{"go.mod": "module homework", "main.go": "package main\nfunc main() {}", "other.go": "package other"}), false},
		{"только тест", "project.zip", archive(t, map[string]string{"go.mod": "module homework", "main_test.go": "package main\nfunc main() {}"}), false},
		{"выход из каталога", "project.zip", archive(t, map[string]string{"../main.go": "package main"}), false},
		{"абсолютный путь", "project.zip", archive(t, map[string]string{"/main.go": "package main"}), false},
		{"путь Windows", "project.zip", archive(t, map[string]string{`C:\main.go`: "package main"}), false},
		{"сжатый большой файл", "project.zip", archive(t, map[string]string{"main.go": strings.Repeat(" ", maxSourceSize+1)}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checks := Inspect(tt.filename, tt.data)
			success := len(checks) > 0
			for _, check := range checks {
				success = success && check.Success
			}
			if success != tt.success {
				t.Fatalf("Успех = %v, ожидался %v; проверки: %+v", success, tt.success, checks)
			}
		})
	}
}

func TestArchiveRejectsDuplicateAndSymlink(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		var buffer bytes.Buffer
		writer := zip.NewWriter(&buffer)
		if symlink {
			header := &zip.FileHeader{Name: "link"}
			header.SetMode(os.ModeSymlink | 0777)
			entry, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			entry.Write([]byte("../outside"))
		} else {
			writer.Create("main.go")
			writer.Create("main.go")
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := readArchive(buffer.Bytes()); err == nil {
			t.Fatal("Недопустимый архив принят")
		}
	}
}

func TestArchiveLimits(t *testing.T) {
	files := make(map[string]string)
	for i := 0; i <= maxEntries; i++ {
		files[strings.Repeat("x", i+1)] = ""
	}
	if _, err := readArchive(archive(t, files)); err == nil {
		t.Fatal("Не сработал лимит количества файлов")
	}
	files = make(map[string]string)
	for i := 0; i < 14; i++ {
		files[strings.Repeat("x", i+1)] = strings.Repeat(" ", maxSourceSize)
	}
	if _, err := readArchive(archive(t, files)); err == nil {
		t.Fatal("Не сработал лимит распакованного размера")
	}
}
