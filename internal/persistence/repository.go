package persistence

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func ValidID(id string) bool { return idPattern.MatchString(id) }

// Repository хранит записи в отдельных файлах с атомарной заменой.
type Repository[T any] struct {
	dir string
	mu  sync.RWMutex
}

func New[T any](dir string) (*Repository[T], error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Repository[T]{dir: dir}, nil
}

func (r *Repository[T]) Save(id string, value T) error {
	if !ValidID(id) {
		return errors.New("некорректный идентификатор")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.dir, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(r.dir, id+".json"))
}

func (r *Repository[T]) Get(id string) (T, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result T
	if !ValidID(id) {
		return result, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(r.dir, id+".json"))
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(data, &result)
	return result, err
}

func (r *Repository[T]) All() ([]T, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	result := make([]T, 0)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var value T
		if err = json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, nil
}
