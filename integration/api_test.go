package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"vyshbuild/internal/analysis"
	"vyshbuild/internal/gateway"
	"vyshbuild/internal/httpkit"
	"vyshbuild/internal/model"
	"vyshbuild/internal/store"
)

type stack struct{ store, analyze, gateway *httptest.Server }

func newStack(t *testing.T, dir string) *stack {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	files, err := store.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	s := &stack{store: httptest.NewServer(files.Handler())}
	analyzer, err := analysis.New(filepath.Join(dir, "analyze"), s.store.URL, client)
	if err != nil {
		t.Fatal(err)
	}
	s.analyze = httptest.NewServer(analyzer.Handler())
	front, err := gateway.New(filepath.Join(dir, "gateway"), s.store.URL, s.analyze.URL, client)
	if err != nil {
		t.Fatal(err)
	}
	s.gateway = httptest.NewServer(front.Handler())
	t.Cleanup(s.close)
	return s
}

func (s *stack) close() { s.gateway.Close(); s.analyze.Close(); s.store.Close() }

func call(t *testing.T, method, url string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func upload(t *testing.T, base, student, assignment, filename, source string) (int, []byte) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.WriteField("student", student); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("assignment_id", assignment); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write([]byte(source)); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(base+"/submissions", writer.FormDataContentType(), &buffer)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("Некорректный JSON: %v; %s", err, data)
	}
	return value
}

func expect(t *testing.T, status, want int, body []byte) {
	t.Helper()
	if status != want {
		t.Fatalf("Статус %d, ожидался %d; %s", status, want, body)
	}
}

func TestSubmissionReportsAndRestart(t *testing.T) {
	dir := t.TempDir()
	s := newStack(t, dir)
	source := "package main\nfunc main() {}\n"
	status, body := upload(t, s.gateway.URL, "Иван Петров", "HW-3", "main.go", source)
	expect(t, status, 201, body)
	result := decode[model.Result](t, body)
	if result.Report == nil || !result.Report.Success || result.Status != "passed" {
		t.Fatalf("Нет успешного отчёта: %s", body)
	}
	id := result.Submission.ID
	status, body = upload(t, s.gateway.URL, "Мария Иванова", "HW-3", "main.go", "package main\nfunc main( {")
	expect(t, status, 201, body)
	failed := decode[model.Result](t, body)
	if failed.Report == nil || failed.Report.Success || failed.Status != "failed" {
		t.Fatalf("Ожидался отрицательный отчёт: %s", body)
	}
	status, body = call(t, "GET", s.gateway.URL+"/assignments/HW-3/reports")
	expect(t, status, 200, body)
	summary := decode[model.Summary](t, body)
	if summary.Total != 2 || summary.Passed != 1 || summary.Failed != 1 || summary.Pending != 0 {
		t.Fatalf("Неверная сводка: %s", body)
	}
	status, body = call(t, "GET", s.gateway.URL+"/artifacts/"+id)
	expect(t, status, 200, body)
	if string(body) != source {
		t.Fatal("Скачанный файл отличается от загруженного")
	}
	status, body = call(t, "GET", s.gateway.URL+"/reports/"+id)
	expect(t, status, 200, body)
	if decode[model.Report](t, body).SubmissionID != id {
		t.Fatal("Отчёт другой сдачи")
	}
	status, body = call(t, "GET", s.gateway.URL+"/assignments/OTHER/reports")
	expect(t, status, 200, body)
	if other := decode[model.Summary](t, body); other.Total != 0 || other.Reports == nil {
		t.Fatal("Пустая сводка должна содержать пустой массив")
	}
	s.close()
	s = newStack(t, dir)
	status, body = call(t, "GET", s.gateway.URL+"/submissions/"+id)
	expect(t, status, 200, body)
	restored := decode[model.Result](t, body)
	if restored.Report == nil || !restored.Report.Success || restored.Submission.Student != "Иван Петров" {
		t.Fatalf("Данные не восстановлены: %s", body)
	}
	status, body = call(t, "GET", s.gateway.URL+"/artifacts/"+id)
	expect(t, status, 200, body)
	if string(body) != source {
		t.Fatal("Артефакт не пережил перезапуск")
	}
}

func TestAnalyzeUnavailableAndRetry(t *testing.T) {
	dir := t.TempDir()
	s := newStack(t, dir)
	s.analyze.Close()
	status, body := upload(t, s.gateway.URL, "Студент", "HW-3", "main.go", "package main\nfunc main() {}")
	expect(t, status, 503, body)
	apiError := decode[httpkit.APIError](t, body)
	if apiError.SubmissionID == "" || apiError.Message == "" {
		t.Fatalf("Нет идентификатора сохранённой сдачи: %s", body)
	}
	s.close()
	s = newStack(t, dir)
	status, body = call(t, "GET", s.gateway.URL+"/submissions/"+apiError.SubmissionID)
	expect(t, status, 200, body)
	pending := decode[model.Result](t, body)
	if pending.Status != "pending" || pending.Report != nil {
		t.Fatalf("Ожидалась сдача без отчёта: %s", body)
	}
	status, body = call(t, "GET", s.gateway.URL+"/assignments/HW-3/reports")
	expect(t, status, 200, body)
	if summary := decode[model.Summary](t, body); summary.Pending != 1 || summary.Total != 1 {
		t.Fatalf("Потеряна сдача: %s", body)
	}
	status, body = call(t, "POST", s.gateway.URL+"/submissions/"+apiError.SubmissionID+"/analyze")
	expect(t, status, 200, body)
	first := decode[model.Result](t, body)
	if first.Report == nil || !first.Report.Success {
		t.Fatalf("Повторный анализ не завершён: %s", body)
	}
	status, body = call(t, "POST", s.gateway.URL+"/submissions/"+apiError.SubmissionID+"/analyze")
	expect(t, status, 200, body)
	second := decode[model.Result](t, body)
	if !first.Report.CreatedAt.Equal(second.Report.CreatedAt) {
		t.Fatal("Повторный запрос создал новый отчёт")
	}
}

func TestStoreUnavailable(t *testing.T) {
	dir := t.TempDir()
	s := newStack(t, dir)
	s.store.Close()
	status, body := upload(t, s.gateway.URL, "Студент", "HW-3", "main.go", "package main\nfunc main() {}")
	expect(t, status, 503, body)
	apiError := decode[httpkit.APIError](t, body)
	if apiError.SubmissionID != "" || apiError.Message == "" {
		t.Fatalf("Неверная ошибка: %s", body)
	}
	status, body = call(t, "GET", s.gateway.URL+"/assignments/HW-3/reports")
	expect(t, status, 200, body)
	if summary := decode[model.Summary](t, body); summary.Total != 0 {
		t.Fatal("Создана сдача без артефакта")
	}
}

func TestInvalidRequests(t *testing.T) {
	s := newStack(t, t.TempDir())
	for _, tc := range []struct {
		name, student, assignment, source string
		status                            int
	}{
		{"пустой студент", " ", "HW-3", "code", 400},
		{"пустое задание", "Студент", "", "code", 400},
		{"недопустимое задание", "Студент", "../HW", "code", 400},
		{"пустой файл", "Студент", "HW-3", "", 400},
		{"большой файл", "Студент", "HW-3", string(bytes.Repeat([]byte("x"), model.MaxFileSize+1)), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := upload(t, s.gateway.URL, tc.student, tc.assignment, "main.go", tc.source)
			expect(t, status, tc.status, body)
		})
	}
	for _, route := range []string{"/submissions/unknown", "/reports/unknown", "/artifacts/unknown"} {
		status, body := call(t, "GET", s.gateway.URL+route)
		expect(t, status, 404, body)
	}
}

func TestDependencyTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		httpkit.JSON(w, 200, []model.Report{})
	}))
	defer slow.Close()
	front, err := gateway.New(t.TempDir(), slow.URL, slow.URL, &http.Client{Timeout: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(front.Handler())
	defer server.Close()
	status, body := call(t, "GET", server.URL+"/assignments/HW-3/reports")
	expect(t, status, 504, body)
	if decode[httpkit.APIError](t, body).Code != "dependency_timeout" {
		t.Fatalf("Неверный код ошибки: %s", body)
	}
}

func TestConcurrentRetry(t *testing.T) {
	dir := t.TempDir()
	s := newStack(t, dir)
	s.analyze.Close()
	status, body := upload(t, s.gateway.URL, "Студент", "HW-3", "main.go", "package main\nfunc main() {}")
	expect(t, status, 503, body)
	id := decode[httpkit.APIError](t, body).SubmissionID
	s.close()
	s = newStack(t, dir)
	type response struct {
		status int
		body   []byte
		err    error
	}
	responses := make(chan response, 8)
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := http.Post(s.gateway.URL+"/submissions/"+id+"/analyze", "application/json", nil)
			if err != nil {
				responses <- response{err: err}
				return
			}
			defer result.Body.Close()
			body, err := io.ReadAll(result.Body)
			responses <- response{status: result.StatusCode, body: body, err: err}
		}()
	}
	group.Wait()
	close(responses)
	var createdAt time.Time
	for result := range responses {
		if result.err != nil {
			t.Fatal(result.err)
		}
		expect(t, result.status, 200, result.body)
		report := decode[model.Result](t, result.body).Report
		if report == nil || !report.Success {
			t.Fatal("Не получен успешный отчёт")
		}
		if createdAt.IsZero() {
			createdAt = report.CreatedAt
		}
		if !createdAt.Equal(report.CreatedAt) {
			t.Fatal("Одновременные запросы создали разные отчёты")
		}
	}
	status, body = call(t, "GET", s.gateway.URL+"/assignments/HW-3/reports")
	expect(t, status, 200, body)
	if summary := decode[model.Summary](t, body); summary.Total != 1 || len(summary.Reports) != 1 {
		t.Fatal("Созданы дубли сдачи")
	}
}
