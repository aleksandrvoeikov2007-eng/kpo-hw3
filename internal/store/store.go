package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"vyshbuild/internal/httpkit"
	"vyshbuild/internal/model"
	"vyshbuild/internal/persistence"
)

type Service struct{ dir string }

func New(dir string) (*Service, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Service{dir: dir}, nil
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", httpkit.Health)
	mux.HandleFunc("POST /artifacts", s.upload)
	mux.HandleFunc("GET /artifacts/{id}", s.download)
	return mux
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	name := r.URL.Query().Get("filename")
	if !persistence.ValidID(id) || name == "" || len(name) > 200 || strings.ContainsAny(name, "/\\\r\n\x00") {
		httpkit.Fail(w, 400, "invalid_artifact", "Некорректный идентификатор или имя файла")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, model.MaxFileSize)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		httpkit.Fail(w, 413, "file_too_large", "Файл превышает 10 МиБ")
		return
	}
	if len(data) == 0 {
		httpkit.Fail(w, 400, "empty_file", "Файл пуст")
		return
	}
	hash := sha256.Sum256(data)
	artifact := model.Artifact{ID: id, Filename: name, Size: len(data), SHA256: hex.EncodeToString(hash[:])}
	dir, err := os.MkdirTemp(s.dir, ".upload-")
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось сохранить файл")
		return
	}
	defer os.RemoveAll(dir)
	meta, err := json.Marshal(artifact)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "data"), data, 0600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0600)
	}
	if err == nil {
		err = os.Rename(dir, filepath.Join(s.dir, id))
	}
	if err != nil {
		if _, existing := os.Stat(filepath.Join(s.dir, id)); existing == nil {
			httpkit.Fail(w, 409, "artifact_exists", "Артефакт уже существует")
			return
		}
		httpkit.Fail(w, 500, "storage_error", "Не удалось сохранить файл")
		return
	}
	httpkit.JSON(w, 201, artifact)
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !persistence.ValidID(id) {
		httpkit.Fail(w, 404, "not_found", "Артефакт не найден")
		return
	}
	dir := filepath.Join(s.dir, id)
	meta, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		httpkit.Fail(w, 404, "not_found", "Артефакт не найден")
		return
	}
	var artifact model.Artifact
	if err != nil || json.Unmarshal(meta, &artifact) != nil {
		httpkit.Fail(w, 500, "storage_error", "Ошибка чтения артефакта")
		return
	}
	f, err := os.Open(filepath.Join(dir, "data"))
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Ошибка чтения файла")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Ошибка чтения файла")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": artifact.Filename}))
	http.ServeContent(w, r, artifact.Filename, info.ModTime(), f)
}
