package analysis

import (
	"archive/zip"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path"
	"sort"
	"strings"
	"vyshbuild/internal/model"
)

const maxSourceSize = 2 << 20
const maxExpandedSize = 25 << 20
const maxEntries = 500

func check(name string, success bool, details string) model.Check {
	return model.Check{Name: name, Success: success, Details: details}
}

// Inspect выполняет эвристическую проверку без запуска кода и загрузки зависимостей.
func Inspect(filename string, data []byte) []model.Check {
	checks := []model.Check{check("Непустой файл", len(data) > 0, "Размер файла должен быть больше нуля")}
	if len(data) == 0 {
		return checks
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".go":
		if len(data) > maxSourceSize {
			return append(checks, check("Размер исходника", false, "Исходник превышает 2 МиБ"))
		}
		files := map[string][]byte{filename: data}
		return append(checks, inspectSources(files)...)
	case ".zip":
		files, err := readArchive(data)
		if err != nil {
			return append(checks, check("ZIP-архив", false, err.Error()))
		}
		checks = append(checks, check("ZIP-архив", true, fmt.Sprintf("Прочитано файлов: %d", len(files))))
		root := ""
		if _, ok := files["go.mod"]; !ok {
			// Допускается одна общая папка-обёртка внутри архива.
			for name := range files {
				prefix, _, found := strings.Cut(name, "/")
				if !found {
					root = ""
					break
				}
				if root == "" {
					root = prefix + "/"
				} else if root != prefix+"/" {
					root = ""
					break
				}
			}
		}
		mod, exists := files[root+"go.mod"]
		validModule := false
		for _, line := range strings.Split(string(mod), "\n") {
			words := strings.Fields(line)
			if len(words) >= 2 && words[0] == "module" && strings.Trim(words[1], "\"") != "" {
				validModule = true
			}
		}
		checks = append(checks, check("Модуль Go", exists && validModule, "В корне проекта нужен go.mod с директивой module"))
		sources := make(map[string][]byte)
		for name, content := range files {
			relative := strings.TrimPrefix(name, root)
			if strings.HasPrefix(relative, "vendor/") || strings.HasPrefix(relative, ".git/") {
				continue
			}
			if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
				sources[name] = content
			}
		}
		return append(checks, inspectSources(sources)...)
	default:
		return append(checks, check("Формат файла", false, "Поддерживаются только .go и .zip с Go-проектом"))
	}
}

func readArchive(data []byte) (map[string][]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("Не удалось прочитать ZIP-архив")
	}
	if len(reader.File) > maxEntries {
		return nil, fmt.Errorf("В архиве больше %d записей", maxEntries)
	}
	files := make(map[string][]byte)
	seen := make(map[string]bool)
	total := int64(0)
	for _, entry := range reader.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if name == "" || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\:\x00") || path.Clean(name) != name {
			return nil, fmt.Errorf("Недопустимый путь в архиве: %q", entry.Name)
		}
		if seen[name] {
			return nil, fmt.Errorf("Повторяющийся путь в архиве: %q", name)
		}
		seen[name] = true
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() {
			return nil, fmt.Errorf("Архив содержит ссылку или специальный файл")
		}
		if entry.UncompressedSize64 > maxSourceSize {
			return nil, fmt.Errorf("Файл %q превышает 2 МиБ", name)
		}
		if entry.UncompressedSize64 > uint64(maxExpandedSize-total) {
			return nil, fmt.Errorf("Распакованный архив превышает 25 МиБ")
		}
		stream, err := entry.Open()
		if err != nil {
			return nil, fmt.Errorf("Не удалось открыть %q", name)
		}
		content, readErr := io.ReadAll(io.LimitReader(stream, maxSourceSize+1))
		closeErr := stream.Close()
		if readErr != nil || closeErr != nil || len(content) > maxSourceSize {
			return nil, fmt.Errorf("Ошибка чтения или превышение размера %q", name)
		}
		total += int64(len(content))
		if total > maxExpandedSize {
			return nil, fmt.Errorf("Распакованный архив превышает 25 МиБ")
		}
		files[name] = content
	}
	return files, nil
}

func inspectSources(files map[string][]byte) []model.Check {
	checks := []model.Check{check("Исходники Go", len(files) > 0, fmt.Sprintf("Найдено исходников без тестов: %d", len(files)))}
	if len(files) == 0 {
		return checks
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	syntaxOK, entryPoint := true, false
	packages := make(map[string]string)
	packagesOK := true
	for _, name := range names {
		file, err := parser.ParseFile(token.NewFileSet(), name, files[name], parser.AllErrors)
		if err != nil {
			syntaxOK = false
			checks = append(checks, check("Синтаксис: "+name, false, err.Error()))
			continue
		}
		dir := path.Dir(name)
		if previous, ok := packages[dir]; ok && previous != file.Name.Name {
			packagesOK = false
		}
		packages[dir] = file.Name.Name
		if file.Name.Name != "main" {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == "main" && fn.Recv == nil && fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0 && fn.Type.TypeParams.NumFields() == 0 && fn.Body != nil {
				entryPoint = true
			}
		}
	}
	checks = append(checks, check("Синтаксис Go", syntaxOK, "Все исходники должны успешно разбираться стандартным парсером Go"))
	checks = append(checks, check("Пакеты", packagesOK, "В одной папке исходники должны относиться к одному пакету"))
	checks = append(checks, check("Точка входа", entryPoint, "Нужна функция main() без параметров и результата в пакете main"))
	return checks
}
