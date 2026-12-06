package httpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

type APIError struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	SubmissionID string `json:"submission_id,omitempty"`
}

type RemoteError struct {
	Status int
	Body   []byte
}

func (e *RemoteError) Error() string { return "сервис вернул ошибку" }

func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("Ошибка записи ответа: %v", err)
	}
}

func Fail(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, APIError{Code: code, Message: message})
}

func Decode(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		Fail(w, 400, "invalid_json", "Некорректное тело JSON")
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		Fail(w, 400, "invalid_json", "Ожидается один объект JSON")
		return false
	}
	return true
}

func Call(ctx context.Context, client *http.Client, method, url string, data []byte, contentType string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (12<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 12<<20 {
		return nil, errors.New("слишком большой ответ сервиса")
	}
	if resp.StatusCode >= 300 {
		return nil, &RemoteError{Status: resp.StatusCode, Body: body}
	}
	return body, nil
}

func Dependency(w http.ResponseWriter, err error, service, submissionID string) {
	status, code := 503, "dependency_unavailable"
	var remote *RemoteError
	if errors.As(err, &remote) && remote.Status >= 500 {
		status = remote.Status
	}
	if errors.Is(err, context.DeadlineExceeded) {
		status, code = 504, "dependency_timeout"
	}
	message := "Сервис " + service + " недоступен. Повторите запрос позже."
	if submissionID != "" {
		message += " Сдача сохранена; повторите анализ по её идентификатору."
	}
	JSON(w, status, APIError{Code: code, Message: message, SubmissionID: submissionID})
}

func Env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func Health(w http.ResponseWriter, r *http.Request) { JSON(w, 200, map[string]string{"status": "ok"}) }

func Serve(addr string, handler http.Handler) {
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("Ошибка остановки: %v", err)
		}
	}()
	log.Printf("Сервис слушает %s", addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
