package model

import "time"

const MaxFileSize = 10 << 20

type Artifact struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Size     int    `json:"size"`
	SHA256   string `json:"sha256"`
}

type Submission struct {
	ID           string    `json:"id"`
	Student      string    `json:"student"`
	AssignmentID string    `json:"assignment_id"`
	Artifact     Artifact  `json:"artifact"`
	CreatedAt    time.Time `json:"created_at"`
}

type Check struct {
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Details string `json:"details"`
}

type Report struct {
	ID           string    `json:"id"`
	SubmissionID string    `json:"submission_id"`
	AssignmentID string    `json:"assignment_id"`
	Status       string    `json:"status"`
	Success      bool      `json:"success"`
	Checks       []Check   `json:"checks"`
	CreatedAt    time.Time `json:"created_at"`
}

type Result struct {
	Submission Submission `json:"submission"`
	Report     *Report    `json:"report"`
	Status     string     `json:"status"`
}

type Summary struct {
	AssignmentID string   `json:"assignment_id"`
	Total        int      `json:"total"`
	Passed       int      `json:"passed"`
	Failed       int      `json:"failed"`
	Pending      int      `json:"pending"`
	Reports      []Result `json:"reports"`
}
