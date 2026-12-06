package gateway

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
	"vyshbuild/internal/httpkit"
	"vyshbuild/internal/model"
	"vyshbuild/internal/persistence"
)

//go:embed web/index.html
var web embed.FS

var assignmentPattern = regexp.MustCompile(`^[a-zA-Z0-9А-Яа-яЁё][a-zA-Z0-9А-Яа-яЁё._-]{0,63}$`)

type Service struct {
	submissions *persistence.Repository[model.Submission]
	storeURL    string
	analyzeURL  string
	client      *http.Client
}

func New(dir, storeURL, analyzeURL string, client *http.Client) (*Service, error) {
	submissions, err := persistence.New[model.Submission](dir)
	if err != nil {
		return nil, err
	}
	return &Service{submissions: submissions, storeURL: strings.TrimRight(storeURL, "/"), analyzeURL: strings.TrimRight(analyzeURL, "/"), client: client}, nil
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", httpkit.Health)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		data, err := web.ReadFile("web/index.html")
		if err != nil {
			httpkit.Fail(w, 500, "page_error", "Не удалось открыть страницу")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})
	mux.HandleFunc("POST /submissions", s.submit)
	mux.HandleFunc("GET /submissions/{id}", s.getSubmission)
	mux.HandleFunc("POST /submissions/{id}/analyze", s.retry)
	mux.HandleFunc("GET /reports/{id}", s.report)
	mux.HandleFunc("GET /assignments/{assignment_id}/reports", s.summary)
	mux.HandleFunc("GET /artifacts/{id}", s.artifact)
	return mux
}

func newID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}

func (s *Service) submit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, model.MaxFileSize+(64<<10))
	err := r.ParseMultipartForm(1 << 20)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpkit.Fail(w, 413, "file_too_large", "Запрос превышает допустимый размер")
			return
		}
		httpkit.Fail(w, 400, "invalid_form", "Ожидается multipart/form-data с полями student, assignment_id и file")
		return
	}
	student := strings.TrimSpace(r.FormValue("student"))
	assignment := strings.TrimSpace(r.FormValue("assignment_id"))
	if student == "" || utf8.RuneCountInString(student) > 120 || !assignmentPattern.MatchString(assignment) {
		httpkit.Fail(w, 400, "invalid_metadata", "Укажите студента (до 120 символов) и задание (до 64 букв, цифр, точек, дефисов или подчёркиваний)")
		return
	}
	if len(r.MultipartForm.File) != 1 || len(r.MultipartForm.File["file"]) != 1 {
		httpkit.Fail(w, 400, "invalid_file", "Нужен ровно один файл в поле file")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpkit.Fail(w, 400, "invalid_file", "Не удалось прочитать файл")
		return
	}
	defer file.Close()
	name := path.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
	if name == "." || len(name) > 200 || strings.ContainsAny(name, "\x00\r\n") {
		httpkit.Fail(w, 400, "invalid_filename", "Некорректное имя файла")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, model.MaxFileSize+1))
	if err != nil {
		httpkit.Fail(w, 400, "invalid_file", "Не удалось прочитать файл")
		return
	}
	if len(data) > model.MaxFileSize {
		httpkit.Fail(w, 413, "file_too_large", "Файл превышает 10 МиБ")
		return
	}
	if len(data) == 0 {
		httpkit.Fail(w, 400, "empty_file", "Нельзя отправить пустой файл")
		return
	}
	id, err := newID()
	if err != nil {
		httpkit.Fail(w, 500, "id_error", "Не удалось создать идентификатор")
		return
	}
	query := url.Values{"id": {id}, "filename": {name}}
	body, err := httpkit.Call(r.Context(), s.client, "POST", s.storeURL+"/artifacts?"+query.Encode(), data, "application/octet-stream")
	if err != nil {
		httpkit.Dependency(w, err, "хранения файлов", "")
		return
	}
	var artifact model.Artifact
	if json.Unmarshal(body, &artifact) != nil || artifact.ID != id || artifact.Size != len(data) {
		httpkit.Fail(w, 502, "invalid_response", "Некорректный ответ хранилища")
		return
	}
	submission := model.Submission{ID: id, Student: student, AssignmentID: assignment, Artifact: artifact, CreatedAt: time.Now().UTC()}
	if err = s.submissions.Save(id, submission); err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось сохранить сведения о сдаче")
		return
	}
	s.analyze(w, r, submission, 201)
}

func (s *Service) load(w http.ResponseWriter, r *http.Request) (model.Submission, bool) {
	submission, err := s.submissions.Get(r.PathValue("id"))
	if errors.Is(err, os.ErrNotExist) {
		httpkit.Fail(w, 404, "not_found", "Сдача не найдена")
		return submission, false
	}
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать сдачу")
		return submission, false
	}
	return submission, true
}

func (s *Service) analyze(w http.ResponseWriter, r *http.Request, submission model.Submission, status int) {
	data, err := json.Marshal(submission)
	if err != nil {
		httpkit.Fail(w, 500, "encoding_error", "Не удалось подготовить анализ")
		return
	}
	body, err := httpkit.Call(r.Context(), s.client, "POST", s.analyzeURL+"/reports", data, "application/json")
	if err != nil {
		httpkit.Dependency(w, err, "анализа", submission.ID)
		return
	}
	var report model.Report
	if json.Unmarshal(body, &report) != nil || report.SubmissionID != submission.ID {
		httpkit.Fail(w, 502, "invalid_response", "Некорректный ответ анализатора")
		return
	}
	httpkit.JSON(w, status, model.Result{Submission: submission, Report: &report, Status: report.Status})
}

func (s *Service) retry(w http.ResponseWriter, r *http.Request) {
	submission, ok := s.load(w, r)
	if ok {
		s.analyze(w, r, submission, 200)
	}
}

func (s *Service) getSubmission(w http.ResponseWriter, r *http.Request) {
	submission, ok := s.load(w, r)
	if !ok {
		return
	}
	body, err := httpkit.Call(r.Context(), s.client, "GET", s.analyzeURL+"/reports/"+submission.ID, nil, "")
	var remote *httpkit.RemoteError
	if errors.As(err, &remote) && remote.Status == 404 {
		httpkit.JSON(w, 200, model.Result{Submission: submission, Status: "pending"})
		return
	}
	if err != nil {
		httpkit.Dependency(w, err, "анализа", submission.ID)
		return
	}
	var report model.Report
	if json.Unmarshal(body, &report) != nil {
		httpkit.Fail(w, 502, "invalid_response", "Некорректный ответ анализатора")
		return
	}
	httpkit.JSON(w, 200, model.Result{Submission: submission, Report: &report, Status: report.Status})
}

func (s *Service) report(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !persistence.ValidID(id) {
		httpkit.Fail(w, 404, "not_found", "Отчёт не найден")
		return
	}
	body, err := httpkit.Call(r.Context(), s.client, "GET", s.analyzeURL+"/reports/"+id, nil, "")
	var remote *httpkit.RemoteError
	if errors.As(err, &remote) && remote.Status == 404 {
		httpkit.Fail(w, 404, "not_found", "Отчёт не найден")
		return
	}
	if err != nil {
		httpkit.Dependency(w, err, "анализа", "")
		return
	}
	var report model.Report
	if json.Unmarshal(body, &report) != nil {
		httpkit.Fail(w, 502, "invalid_response", "Некорректный ответ анализатора")
		return
	}
	httpkit.JSON(w, 200, report)
}

func (s *Service) summary(w http.ResponseWriter, r *http.Request) {
	assignment := r.PathValue("assignment_id")
	if !assignmentPattern.MatchString(assignment) {
		httpkit.Fail(w, 400, "invalid_assignment", "Некорректный идентификатор задания")
		return
	}
	body, err := httpkit.Call(r.Context(), s.client, "GET", s.analyzeURL+"/assignments/"+url.PathEscape(assignment)+"/reports", nil, "")
	if err != nil {
		httpkit.Dependency(w, err, "анализа", "")
		return
	}
	var reports []model.Report
	if json.Unmarshal(body, &reports) != nil {
		httpkit.Fail(w, 502, "invalid_response", "Некорректный ответ анализатора")
		return
	}
	bySubmission := make(map[string]model.Report)
	for _, report := range reports {
		bySubmission[report.SubmissionID] = report
	}
	submissions, err := s.submissions.All()
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать сдачи")
		return
	}
	result := model.Summary{AssignmentID: assignment, Reports: make([]model.Result, 0)}
	for _, submission := range submissions {
		if submission.AssignmentID != assignment {
			continue
		}
		row := model.Result{Submission: submission, Status: "pending"}
		result.Total++
		if report, ok := bySubmission[submission.ID]; ok {
			row.Report = &report
			row.Status = report.Status
			if report.Success {
				result.Passed++
			} else {
				result.Failed++
			}
		} else {
			result.Pending++
		}
		result.Reports = append(result.Reports, row)
	}
	sort.Slice(result.Reports, func(i, j int) bool {
		return result.Reports[i].Submission.CreatedAt.Before(result.Reports[j].Submission.CreatedAt)
	})
	httpkit.JSON(w, 200, result)
}

func (s *Service) artifact(w http.ResponseWriter, r *http.Request) {
	submission, err := s.submissions.Get(r.PathValue("id"))
	if errors.Is(err, os.ErrNotExist) {
		httpkit.Fail(w, 404, "not_found", "Артефакт не найден")
		return
	}
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать сдачу")
		return
	}
	data, err := httpkit.Call(r.Context(), s.client, "GET", s.storeURL+"/artifacts/"+submission.Artifact.ID, nil, "")
	if err != nil {
		httpkit.Dependency(w, err, "хранения файлов", "")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": submission.Artifact.Filename}))
	w.Write(data)
}
