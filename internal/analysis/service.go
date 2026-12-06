package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"
	"vyshbuild/internal/httpkit"
	"vyshbuild/internal/model"
	"vyshbuild/internal/persistence"
)

type Service struct {
	reports  *persistence.Repository[model.Report]
	storeURL string
	client   *http.Client
	mu       sync.Mutex
}

func New(dir, storeURL string, client *http.Client) (*Service, error) {
	reports, err := persistence.New[model.Report](dir)
	if err != nil {
		return nil, err
	}
	return &Service{reports: reports, storeURL: storeURL, client: client}, nil
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", httpkit.Health)
	mux.HandleFunc("POST /reports", s.analyze)
	mux.HandleFunc("GET /reports/{id}", s.get)
	mux.HandleFunc("GET /assignments/{assignment_id}/reports", s.list)
	return mux
}

func (s *Service) analyze(w http.ResponseWriter, r *http.Request) {
	var submission model.Submission
	if !httpkit.Decode(w, r, &submission) {
		return
	}
	if !persistence.ValidID(submission.ID) || !persistence.ValidID(submission.Artifact.ID) || submission.AssignmentID == "" || submission.Artifact.Filename == "" {
		httpkit.Fail(w, 400, "invalid_submission", "Некорректные данные сдачи")
		return
	}
	// Повторный анализ одной сдачи возвращает уже сохранённый отчёт.
	s.mu.Lock()
	defer s.mu.Unlock()
	if report, err := s.reports.Get(submission.ID); err == nil {
		if report.AssignmentID != submission.AssignmentID {
			httpkit.Fail(w, 409, "report_conflict", "Отчёт относится к другому заданию")
			return
		}
		httpkit.JSON(w, 200, report)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать отчёт")
		return
	}
	data, err := httpkit.Call(r.Context(), s.client, "GET", s.storeURL+"/artifacts/"+submission.Artifact.ID, nil, "")
	if err != nil {
		httpkit.Dependency(w, err, "хранения файлов", "")
		return
	}
	hash := sha256.Sum256(data)
	if len(data) != submission.Artifact.Size || hex.EncodeToString(hash[:]) != submission.Artifact.SHA256 {
		httpkit.Fail(w, 502, "artifact_mismatch", "Размер или контрольная сумма артефакта не совпадают")
		return
	}
	checks := Inspect(submission.Artifact.Filename, data)
	success := true
	for _, c := range checks {
		if !c.Success {
			success = false
		}
	}
	status := "failed"
	if success {
		status = "passed"
	}
	report := model.Report{ID: submission.ID, SubmissionID: submission.ID, AssignmentID: submission.AssignmentID, Status: status, Success: success, Checks: checks, CreatedAt: time.Now().UTC()}
	if err = s.reports.Save(report.ID, report); err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось сохранить отчёт")
		return
	}
	httpkit.JSON(w, 201, report)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	report, err := s.reports.Get(r.PathValue("id"))
	if errors.Is(err, os.ErrNotExist) {
		httpkit.Fail(w, 404, "not_found", "Отчёт не найден")
		return
	}
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать отчёт")
		return
	}
	httpkit.JSON(w, 200, report)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	reports, err := s.reports.All()
	if err != nil {
		httpkit.Fail(w, 500, "storage_error", "Не удалось прочитать отчёты")
		return
	}
	result := make([]model.Report, 0)
	for _, report := range reports {
		if report.AssignmentID == r.PathValue("assignment_id") {
			result = append(result, report)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.Before(result[j].CreatedAt) })
	httpkit.JSON(w, 200, result)
}
