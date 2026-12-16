package hostsecurity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

const (
	clamReportFile  = clamStateDir + "/reports.json"
	clamReportLimit = 100
	clamReportAge   = 30 * 24 * time.Hour

	// The scan stores at most three sources' findings per site. Page
	// their text independently of the reports and the console transcript.
	clamFindingPageSize  = 20
	clamFindingPageBytes = 128 << 10
)

// ClamAVReportSummary describes a report without loading its individual findings
// across the helper connection.
type ClamAVReportSummary struct {
	ID           string    `json:"id"`
	Job          string    `json:"job,omitempty"`
	Domain       string    `json:"domain"`
	At           time.Time `json:"at"`
	Status       string    `json:"status"`
	FindingCount int       `json:"finding_count"`
	Error        string    `json:"error,omitempty"`
}

type ClamAVFindingPage struct {
	Findings   []string `json:"findings"`
	NextOffset *int     `json:"next_offset,omitempty"`
}

type ClamAVReportArgs struct {
	ID     string `json:"id"`
	Offset int    `json:"offset,omitempty"`
}

var clamAVReportID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidClamAVReportID(id string) bool { return clamAVReportID.MatchString(id) }

func reportID(report ClamAVReport) string {
	// The observation is immutable and scans run under the host ClamAV lock.
	// Include the observation time and domain so fixed-name legacy jobs and
	// reports with no job reference have stable IDs too.
	digest := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s", report.Job, report.Domain, report.At.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(digest[:])
}

func (c clamManager) clamReportSummaries(job string) ([]ClamAVReportSummary, error) {
	items := []ClamAVReportSummary{}
	err := c.visitClamReports(time.Now().UTC(), func(report ClamAVReport) bool {
		if job == "" || report.Job == job {
			items = append(items, ClamAVReportSummary{
				ID: reportID(report), Job: report.Job, Domain: report.Domain, At: report.At,
				Status: report.Status, FindingCount: len(report.Findings), Error: report.Error,
			})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ClamAVReportFindings reads one page from a still-retained report. Existing
// bookmarks continue to address the report when newer observations arrive.
func (m Manager) ClamAVReportFindings(id string, offset int) (ClamAVFindingPage, error) {
	return m.clam().reportFindings(id, offset)
}

func (c clamManager) reportFindings(id string, offset int) (ClamAVFindingPage, error) {
	if !ValidClamAVReportID(id) || offset < 0 {
		return ClamAVFindingPage{}, validationError("invalid report or offset")
	}
	var findings []string
	found := false
	err := c.visitClamReports(time.Now().UTC(), func(report ClamAVReport) bool {
		if reportID(report) != id {
			return true
		}
		findings = report.Findings
		found = true
		return false
	})
	if err != nil {
		return ClamAVFindingPage{}, ioError(err)
	}
	if !found {
		return ClamAVFindingPage{}, notFoundError("no such ClamAV report", os.ErrNotExist)
	}
	start := min(max(0, offset), len(findings))
	page := ClamAVFindingPage{Findings: []string{}}
	remaining := clamFindingPageBytes
	for _, finding := range findings[start:min(start+clamFindingPageSize, len(findings))] {
		value, err := json.Marshal(finding)
		if err != nil {
			return ClamAVFindingPage{}, err
		}
		remaining -= len(value) + 1
		if remaining < 0 {
			if len(page.Findings) == 0 {
				return ClamAVFindingPage{}, errors.New("ClamAV finding exceeds the maximum report size")
			}
			break
		}
		page.Findings = append(page.Findings, finding)
	}
	if next := start + len(page.Findings); next < len(findings) {
		page.NextOffset = &next
	}
	return page, nil
}

// visitClamReports streams the existing newest-first report file. The visitor
// may stop after finding its report. Summary reads release each report's
// findings as soon as they have been counted.
func (c clamManager) visitClamReports(now time.Time, visit func(ClamAVReport) bool) error {
	f, err := os.Open(c.path(clamReportFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	delim, err := dec.Token()
	if err != nil {
		return err
	}
	if delim != json.Delim('[') {
		return errors.New("invalid ClamAV report history")
	}
	for count := 0; dec.More(); {
		var report ClamAVReport
		if err := dec.Decode(&report); err != nil {
			return err
		}
		if now.Sub(report.At) > clamReportAge {
			continue
		}
		count++
		if !visit(report) || count == clamReportLimit {
			return nil
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid ClamAV report history")
	}
	return nil
}

func (c clamManager) clamReports(now time.Time) ([]ClamAVReport, error) {
	reports := []ClamAVReport{}
	err := c.visitClamReports(now, func(report ClamAVReport) bool {
		reports = append(reports, report)
		return true
	})
	return reports, err
}

func (c clamManager) saveClamReport(report ClamAVReport) error {
	reports, err := c.clamReports(report.At)
	if err != nil {
		return err
	}
	reports = append([]ClamAVReport{report}, reports...)
	b, err := json.Marshal(reports[:min(len(reports), clamReportLimit)])
	if err != nil {
		return err
	}
	return c.write(clamReportFile, b, 0600)
}
