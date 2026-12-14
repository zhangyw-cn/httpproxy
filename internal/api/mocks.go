package api

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhangyw-cn/httpproxy/internal/config"
	"github.com/zhangyw-cn/httpproxy/internal/mock"
)

const mockProfileSuffix = ".mock"

// mockProfileJSON is one row of the mock list.
type mockProfileJSON struct {
	Name  string `json:"name"`
	Rules int    `json:"rules"`
	Error string `json:"error"`
}

type mocksListJSON struct {
	Active      string            `json:"active"`
	ActiveError string            `json:"active_error"`
	Profiles    []mockProfileJSON `json:"profiles"`
}

type mockDetailJSON struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type mockSaveJSON struct {
	Name  string `json:"name"`
	Rules int    `json:"rules"`
}

type mockErrorJSON struct {
	Error  string `json:"error"`
	Line   int    `json:"line,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// SetMockProfiles installs the profile store. It is called once at startup,
// before the listeners accept requests.
func (s *Server) SetMockProfiles(p *mock.Profiles) {
	s.mockProfiles = p
}

// InitMock loads and applies the profile named by config.yaml. A non-empty
// name that is missing or invalid is an error: the process must not silently
// fall back to forwarding without the configured program.
func (s *Server) InitMock() error {
	if s.session == nil {
		return nil
	}
	file, _ := s.session.Snapshot()
	raw := strings.TrimSpace(file.MockProfile)
	if raw == "" {
		s.applyMockProgram("", mock.Empty())
		return nil
	}
	if !mock.ValidName(raw) {
		return fmt.Errorf("mock profile %q: %w", raw, mock.ErrInvalidName)
	}
	if s.mockProfiles == nil {
		return fmt.Errorf("mock profile %q: %w", raw, mock.ErrNotFound)
	}
	prog, err := s.loadMockProgram(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", s.mockProfilePath(raw), err)
	}
	s.applyMockProgram(raw, prog)
	return nil
}

// loadMockProgram reads and parses the named profile. The empty name is the
// "mock off" case and yields an empty program.
func (s *Server) loadMockProgram(name string) (*mock.Program, error) {
	if name == "" {
		return mock.Empty(), nil
	}
	clean, ok := cleanMockName(name)
	if !ok {
		return nil, mock.ErrInvalidName
	}
	if s.mockProfiles == nil {
		return nil, mock.ErrNotFound
	}
	data, err := s.mockProfiles.Read(clean)
	if err != nil {
		return nil, err
	}
	prog, err := mock.Parse(data)
	if err != nil {
		return nil, err
	}
	return prog, nil
}

// applyMockProgram records the applied profile and installs it on the proxy.
// The proxy call happens after releasing mockMu so the proxy lock is never
// nested inside the API lock.
func (s *Server) applyMockProgram(name string, prog *mock.Program) {
	var modTime time.Time
	var size int64
	if name != "" && s.mockProfiles != nil {
		if info, err := os.Stat(s.mockProfilePath(name)); err == nil {
			modTime = info.ModTime()
			size = info.Size()
		}
	}
	s.applyMockProgramStat(name, prog, modTime, size)
}

// applyMockProgramStat is applyMockProgram with the stat the caller already
// read, so a file changing between the read and the apply cannot make the
// cached stat hide the change from the next refresh.
func (s *Server) applyMockProgramStat(name string, prog *mock.Program, modTime time.Time, size int64) {
	if prog == nil {
		prog = mock.Empty()
	}
	s.mockMu.Lock()
	s.mockActive = name
	s.mockRules = prog.RuleCount()
	s.mockErr = ""
	s.mockModTime = modTime
	s.mockSize = size
	s.mockMu.Unlock()

	if s.proxy != nil {
		s.proxy.SetMockProfileName(name)
		s.proxy.SetMock(prog)
	}
}

// setMockActive records a renamed active profile and forgets the cached file
// stat so the next refresh reloads the file under its new name.
func (s *Server) setMockActive(name string) {
	s.mockMu.Lock()
	s.mockActive = name
	s.mockModTime = time.Time{}
	s.mockSize = 0
	s.mockMu.Unlock()
}

func (s *Server) setMockError(msg string) {
	s.mockMu.Lock()
	s.mockErr = msg
	s.mockMu.Unlock()
}

func (s *Server) mockState() (active string, rules int, errMsg string) {
	s.mockMu.Lock()
	defer s.mockMu.Unlock()
	return s.mockActive, s.mockRules, s.mockErr
}

// refreshActiveMock re-reads the active profile when its file changed since
// the last successful apply. A bad or missing file keeps the last good program
// and only records active_error.
func (s *Server) refreshActiveMock() {
	if s.mockProfiles == nil {
		return
	}
	active, _, _ := s.mockState()
	if active == "" {
		return
	}
	s.mockMu.Lock()
	modTime, size := s.mockModTime, s.mockSize
	s.mockMu.Unlock()

	path := s.mockProfilePath(active)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.setMockError("文件不存在")
		} else {
			s.setMockError("无法读取配置")
		}
		return
	}
	if info.ModTime().Equal(modTime) && info.Size() == size {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		s.setMockError("无法读取配置")
		return
	}
	prog, err := mock.Parse(data)
	if err != nil {
		s.setMockError(err.Error())
		return
	}
	s.applyMockProgramStat(active, prog, info.ModTime(), info.Size())
}

// mocksList builds the GET /api/mocks body. The active profile is sorted first
// even when its file is missing from the directory listing.
func (s *Server) mocksList() (mocksListJSON, error) {
	active, activeRules, activeErr := s.mockState()
	out := mocksListJSON{
		Active:      active,
		ActiveError: activeErr,
		Profiles:    []mockProfileJSON{},
	}
	if s.mockProfiles == nil {
		return out, nil
	}
	names, err := s.mockProfiles.List()
	if err != nil {
		return mocksListJSON{}, err
	}

	var activeEntry mockProfileJSON
	rest := make([]mockProfileJSON, 0, len(names))
	activeFound := false
	for _, name := range names {
		entry := s.mockProfileEntry(name)
		if active != "" && strings.EqualFold(name, active) {
			activeEntry = entry
			activeFound = true
			continue
		}
		rest = append(rest, entry)
	}

	if activeFound {
		out.Profiles = append(out.Profiles, activeEntry)
	} else if active != "" {
		out.Profiles = append(out.Profiles, mockProfileJSON{
			Name:  active,
			Rules: activeRules,
			Error: activeErr,
		})
	}
	out.Profiles = append(out.Profiles, rest...)
	return out, nil
}

func (s *Server) mockProfileEntry(name string) mockProfileJSON {
	entry := mockProfileJSON{Name: name}
	data, err := s.mockProfiles.Read(name)
	if err != nil {
		entry.Error = mockReadMessage(err)
		return entry
	}
	prog, err := mock.Parse(data)
	if err != nil {
		entry.Error = err.Error()
		return entry
	}
	entry.Rules = prog.RuleCount()
	return entry
}

func mockReadMessage(err error) string {
	switch {
	case errors.Is(err, mock.ErrNotFound):
		return "配置不存在"
	case errors.Is(err, mock.ErrInvalidName):
		return "配置名不合法"
	default:
		return "无法读取配置"
	}
}

// cleanMockName trims and validates a profile name.
func cleanMockName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if !mock.ValidName(name) {
		return "", false
	}
	return name, true
}

func (s *Server) mockProfilePath(name string) string {
	return filepath.Join(s.mockProfiles.Dir(), name+mockProfileSuffix)
}

// configuredMockName reports the profile name stored in config.yaml.
func (s *Server) configuredMockName() string {
	if s.session == nil {
		return ""
	}
	file, _ := s.session.Snapshot()
	if name, ok := cleanMockName(file.MockProfile); ok {
		return name
	}
	return strings.TrimSpace(file.MockProfile)
}

func (s *Server) isActiveMock(name string) bool {
	active, _, _ := s.mockState()
	if active != "" && strings.EqualFold(name, active) {
		return true
	}
	configured := s.configuredMockName()
	return configured != "" && strings.EqualFold(name, configured)
}

func (s *Server) listMocks(w http.ResponseWriter, _ *http.Request) {
	s.refreshActiveMock()
	list, err := s.mocksList()
	if err != nil {
		writeMockError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getMock(w http.ResponseWriter, r *http.Request) {
	if s.mockProfiles == nil {
		writeJSON(w, http.StatusNotFound, mockErrorJSON{Error: "配置不存在"})
		return
	}
	name, ok := cleanMockName(r.PathValue("name"))
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	data, err := s.mockProfiles.Read(name)
	if err != nil {
		writeMockError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, mockDetailJSON{Name: name, Content: string(data)})
}

func (s *Server) putMock(w http.ResponseWriter, r *http.Request) {
	if s.mockProfiles == nil {
		writeJSON(w, http.StatusNotFound, mockErrorJSON{Error: "配置不存在"})
		return
	}
	name, ok := cleanMockName(r.PathValue("name"))
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	raw, err := decodeHostsBody(r, "content")
	if err != nil {
		writeConfigError(w, err)
		return
	}
	content, ok := decodeStringField(raw, "content")
	if !ok {
		writeConfigError(w, config.ErrJSON)
		return
	}

	prog, err := mock.Parse([]byte(content))
	if err != nil {
		writeMockError(w, err)
		return
	}
	if err := s.mockProfiles.Write(name, []byte(content)); err != nil {
		writeMockError(w, err)
		return
	}
	if s.isActiveMock(name) {
		s.applyMockProgram(name, prog)
	}
	writeJSON(w, http.StatusOK, mockSaveJSON{Name: name, Rules: prog.RuleCount()})
}

func (s *Server) createMock(w http.ResponseWriter, r *http.Request) {
	if s.mockProfiles == nil {
		writeMockError(w, errNoMockProfiles)
		return
	}
	raw, err := decodeHostsBody(r, "name")
	if err != nil {
		writeConfigError(w, err)
		return
	}
	rawName, ok := decodeStringField(raw, "name")
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	name, ok := cleanMockName(rawName)
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	if err := s.mockProfiles.Create(name); err != nil {
		writeMockError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) activateMock(w http.ResponseWriter, r *http.Request) {
	raw, err := decodeHostsBody(r, "active")
	if err != nil {
		writeConfigError(w, err)
		return
	}
	rawActive, ok := decodeStringField(raw, "active")
	if !ok {
		writeJSON(w, http.StatusBadRequest, mockErrorJSON{Error: "Mock 配置名必须是字符串"})
		return
	}
	name := ""
	if strings.TrimSpace(rawActive) != "" {
		name, ok = cleanMockName(rawActive)
		if !ok {
			writeMockError(w, mock.ErrInvalidName)
			return
		}
	}

	prog, err := s.loadMockProgram(name)
	if err != nil {
		writeActiveMockError(w, err)
		return
	}
	if s.session == nil {
		writeConfigError(w, errors.New("nil session"))
		return
	}
	if _, err := s.session.SetMockProfile(name, nil); err != nil {
		writeConfigError(w, err)
		return
	}
	s.applyMockProgram(name, prog)

	list, err := s.mocksList()
	if err != nil {
		writeMockError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) renameMock(w http.ResponseWriter, r *http.Request) {
	if s.mockProfiles == nil {
		writeJSON(w, http.StatusNotFound, mockErrorJSON{Error: "配置不存在"})
		return
	}
	oldName, ok := cleanMockName(r.PathValue("name"))
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	raw, err := decodeHostsBody(r, "name")
	if err != nil {
		writeConfigError(w, err)
		return
	}
	rawName, ok := decodeStringField(raw, "name")
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	newName, ok := cleanMockName(rawName)
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}

	wasActive := s.isActiveMock(oldName)
	if err := s.mockProfiles.Rename(oldName, newName); err != nil {
		writeMockError(w, err)
		return
	}
	if !wasActive {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if s.session == nil {
		_ = s.mockProfiles.Rename(newName, oldName)
		writeConfigError(w, errors.New("nil session"))
		return
	}
	if _, err := s.session.SetMockProfile(newName, nil); err != nil {
		_ = s.mockProfiles.Rename(newName, oldName)
		writeConfigError(w, err)
		return
	}
	s.setMockActive(newName)
	s.refreshActiveMock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteMock(w http.ResponseWriter, r *http.Request) {
	if s.mockProfiles == nil {
		writeJSON(w, http.StatusNotFound, mockErrorJSON{Error: "配置不存在"})
		return
	}
	name, ok := cleanMockName(r.PathValue("name"))
	if !ok {
		writeMockError(w, mock.ErrInvalidName)
		return
	}
	if s.isActiveMock(name) {
		writeJSON(w, http.StatusConflict, mockErrorJSON{Error: "当前启用的 Mock 配置不能删除"})
		return
	}
	if err := s.mockProfiles.Delete(name); err != nil {
		writeMockError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errNoMockProfiles = errors.New("mock profiles are not configured")

// writeActiveMockError is the activation case: a target profile that does not
// exist is a client error, not a 404.
func writeActiveMockError(w http.ResponseWriter, err error) {
	var parseErr *mock.ParseError
	switch {
	case errors.As(err, &parseErr):
		writeJSON(w, http.StatusBadRequest, mockErrorJSON{
			Error:  "当前启用的 Mock 配置无效",
			Line:   parseErr.Line,
			Detail: parseErr.Error(),
		})
	case errors.Is(err, mock.ErrNotFound):
		writeJSON(w, http.StatusBadRequest, mockErrorJSON{Error: "配置不存在"})
	case errors.Is(err, mock.ErrInvalidName):
		writeJSON(w, http.StatusBadRequest, mockErrorJSON{Error: "配置名不合法"})
	default:
		writeMockError(w, err)
	}
}

func writeMockError(w http.ResponseWriter, err error) {
	status, msg, line := http.StatusInternalServerError, "无法写入配置", 0
	var parseErr *mock.ParseError
	switch {
	case errors.As(err, &parseErr):
		status = http.StatusBadRequest
		line = parseErr.Line
		msg = parseErr.Error()
	case errors.Is(err, mock.ErrInvalidName):
		status, msg = http.StatusBadRequest, "配置名不合法"
	case errors.Is(err, mock.ErrExists):
		status, msg = http.StatusConflict, "同名配置已存在"
	case errors.Is(err, mock.ErrNotFound):
		status, msg = http.StatusNotFound, "配置不存在"
	}
	writeJSON(w, status, mockErrorJSON{Error: msg, Line: line})
}
