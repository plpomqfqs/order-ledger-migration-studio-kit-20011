// Behavior verifier for the order ledger migration task.
//
// Default mode is a clean-checkout end-to-end self-check. It copies the
// workspace into temporary directories and verifies three stages without
// modifying the checkout: the unmodified baseline fails as expected, the
// reference patch passes, and the alternative patch passes. Both patches are
// parsed and applied by this program with only the Go standard library.
//
// The suite builds each workspace service, drives HTTP routes, checks the
// console contract, restarts the process against a temporary data file, and
// recomputes migration and ledger hashes from public responses.
//
// It runs in a clean Go Alpine container with no Python, patch, or git
// available:
//
//	go run eval_logs/verify_behavior.go
//
// Use --workspace-only to grade only the current workspace copy instead of
// running the three-stage clean-checkout gate.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type obj = map[string]any

const genesis = "0000000000000000000000000000000000000000000000000000000000000000"

var (
	passed              int
	failed              int
	failures            []string
	root                string
	verboseChecks       bool
	reportCheckFailures bool
)

func check(name string, condition bool, detail ...string) {
	if condition {
		passed++
		if verboseChecks {
			fmt.Printf("PASS %s\n", name)
		}
		return
	}
	failed++
	failures = append(failures, name)
	if verboseChecks || reportCheckFailures {
		suffix := ""
		if len(detail) > 0 && detail[0] != "" {
			suffix = " :: " + detail[0]
		}
		fmt.Printf("FAIL %s%s\n", name, suffix)
	}
}

func str(o obj, key string) string {
	if o == nil {
		return ""
	}
	if v, ok := o[key].(string); ok {
		return v
	}
	return ""
}

func num(o obj, key string) float64 {
	if o == nil {
		return 0
	}
	if v, ok := o[key].(float64); ok {
		return v
	}
	return 0
}

func boolean(o obj, key string) bool {
	if o == nil {
		return false
	}
	v, _ := o[key].(bool)
	return v
}

func isNull(o obj, key string) bool {
	if o == nil {
		return false
	}
	v, ok := o[key]
	return ok && v == nil
}

func arr(o obj, key string) []any {
	if o == nil {
		return nil
	}
	if v, ok := o[key].([]any); ok {
		return v
	}
	return nil
}

func asObj(v any) obj {
	if o, ok := v.(obj); ok {
		return o
	}
	return obj{}
}

func objs(list []any) []obj {
	out := make([]obj, 0, len(list))
	for _, item := range list {
		out = append(out, asObj(item))
	}
	return out
}

func seqs(list []obj) []float64 {
	out := make([]float64, 0, len(list))
	for _, item := range list {
		out = append(out, num(item, "seq"))
	}
	return out
}

func errorCode(payload obj) string {
	if payload == nil {
		return ""
	}
	if e, ok := payload["error"].(obj); ok {
		return str(e, "code")
	}
	return str(payload, "code")
}

func formatNum(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func eventHash(event obj) string {
	text := strings.Join([]string{
		formatNum(num(event, "seq")),
		str(event, "order_id"),
		str(event, "type"),
		str(event, "from_status"),
		str(event, "to_status"),
		str(event, "actor"),
		str(event, "reason"),
		str(event, "occurred_at"),
		str(event, "prev_hash"),
	}, "|")
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// findRoot locates the repository root (the directory holding workspace/ and
// eval_logs/) from the working directory or this source file, so the verifier
// works whether it is launched from the root or from inside workspace/.
func findRoot() (string, error) {
	var candidates []string
	if wd, err := os.Getwd(); err == nil {
		for dir := wd; ; dir = filepath.Dir(dir) {
			candidates = append(candidates, dir)
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		candidates = append(candidates, filepath.Dir(filepath.Dir(file)))
	}
	for _, dir := range candidates {
		if st, err := os.Stat(filepath.Join(dir, "workspace", "go.mod")); err == nil && !st.IsDir() {
			if st, err := os.Stat(filepath.Join(dir, "eval_logs")); err == nil && st.IsDir() {
				return dir, nil
			}
		}
	}
	return "", fmt.Errorf("repository root not found from working directory")
}

func goBinary() string {
	if path, err := exec.LookPath("go"); err == nil {
		return path
	}
	return "/usr/local/go/bin/go"
}

func goEnv() []string {
	env := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GOPROXY=") || strings.HasPrefix(kv, "GOSUMDB=") || strings.HasPrefix(kv, "CGO_ENABLED=") || strings.HasPrefix(kv, "GOFLAGS=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
}

func runGoCommand(dir string, args ...string) (string, error) {
	cmd := exec.Command(goBinary(), args...)
	cmd.Dir = dir
	cmd.Env = goEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("unsupported symlink in workspace: %s", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func snapshotTree(treeRoot string) (map[string]string, error) {
	snapshot := map[string]string{}
	err := filepath.WalkDir(treeRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(treeRoot, path)
		if err != nil {
			return err
		}
		if rel == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			snapshot[rel] = "symlink:" + target
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		snapshot[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	return snapshot, err
}

func snapshotChanged(before, after map[string]string) []string {
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	changed := []string{}
	for key := range keys {
		if before[key] != after[key] {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	return changed
}

var hunkHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []string
}

type diffSection struct {
	oldPath string
	newPath string
	hasOld  bool
	hasNew  bool
	hunks   []diffHunk
}

type patchOperation struct {
	action  string
	oldPath string
	newPath string
	hasOld  bool
	content string
}

func cleanDiffPath(raw string) (string, bool, error) {
	raw = strings.TrimSpace(strings.SplitN(raw, "\t", 2)[0])
	if raw == "/dev/null" {
		return "", false, nil
	}
	raw = strings.TrimPrefix(raw, "a/")
	raw = strings.TrimPrefix(raw, "b/")
	if raw == "" || filepath.IsAbs(raw) {
		return "", false, fmt.Errorf("unsafe diff path: %q", raw)
	}
	clean := filepath.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("unsafe diff path: %q", raw)
	}
	return clean, true, nil
}

func parseUnifiedDiff(text string) ([]diffSection, error) {
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if text == "" {
		return nil, fmt.Errorf("empty diff")
	}
	sections := []diffSection{}
	var current *diffSection
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			sections = append(sections, diffSection{})
			current = &sections[len(sections)-1]
			continue
		}
		if current == nil {
			if strings.TrimSpace(line) != "" {
				return nil, fmt.Errorf("diff content appears before the first file header")
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "rename from "):
			path, hasPath, err := cleanDiffPath(strings.TrimPrefix(line, "rename from "))
			if err != nil {
				return nil, err
			}
			current.oldPath, current.hasOld = path, hasPath
		case strings.HasPrefix(line, "rename to "):
			path, hasPath, err := cleanDiffPath(strings.TrimPrefix(line, "rename to "))
			if err != nil {
				return nil, err
			}
			current.newPath, current.hasNew = path, hasPath
		case strings.HasPrefix(line, "--- "):
			path, hasPath, err := cleanDiffPath(strings.TrimPrefix(line, "--- "))
			if err != nil {
				return nil, err
			}
			current.oldPath, current.hasOld = path, hasPath
		case strings.HasPrefix(line, "+++ "):
			path, hasPath, err := cleanDiffPath(strings.TrimPrefix(line, "+++ "))
			if err != nil {
				return nil, err
			}
			current.newPath, current.hasNew = path, hasPath
		case strings.HasPrefix(line, "@@ "):
			match := hunkHeaderRE.FindStringSubmatch(line)
			if match == nil {
				return nil, fmt.Errorf("malformed hunk header: %s", line)
			}
			parseCount := func(value string) int {
				if value == "" {
					return 1
				}
				parsed, _ := strconv.Atoi(value)
				return parsed
			}
			oldStart, _ := strconv.Atoi(match[1])
			newStart, _ := strconv.Atoi(match[3])
			current.hunks = append(current.hunks, diffHunk{
				oldStart: oldStart,
				oldCount: parseCount(match[2]),
				newStart: newStart,
				newCount: parseCount(match[4]),
			})
		case len(current.hunks) > 0 && line != "" && strings.ContainsRune(" +-\\", rune(line[0])):
			last := len(current.hunks) - 1
			current.hunks[last].lines = append(current.hunks[last].lines, line)
		case strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "new file mode ") || strings.HasPrefix(line, "deleted file mode ") || strings.HasPrefix(line, "similarity index "):
			continue
		case strings.TrimSpace(line) == "":
			continue
		default:
			return nil, fmt.Errorf("unsupported diff line: %s", line)
		}
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("no file sections found")
	}
	return sections, nil
}

func splitFileLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func applyDiffHunks(sourceLines []string, hunks []diffHunk, label string) ([]string, error) {
	result := []string{}
	cursor := 0
	for _, hunk := range hunks {
		start := hunk.oldStart - 1
		if hunk.oldCount == 0 {
			start = hunk.oldStart
		}
		if start < cursor || start > len(sourceLines) {
			return nil, fmt.Errorf("%s: hunk starts outside the source file", label)
		}
		result = append(result, sourceLines[cursor:start]...)
		cursor = start
		oldSeen := 0
		newSeen := 0
		noNewline := false
		for _, line := range hunk.lines {
			marker := line[0]
			content := line[1:]
			if marker == '\\' {
				noNewline = true
				continue
			}
			if marker == ' ' || marker == '-' {
				if cursor >= len(sourceLines) || sourceLines[cursor] != content {
					expected := "<end of file>"
					if cursor < len(sourceLines) {
						expected = sourceLines[cursor]
					}
					return nil, fmt.Errorf("%s: context mismatch, expected %q, found %q", label, content, expected)
				}
				cursor++
				oldSeen++
			}
			if marker == ' ' || marker == '+' {
				result = append(result, content)
				newSeen++
			} else if marker != '-' {
				return nil, fmt.Errorf("%s: unsupported hunk marker %q", label, marker)
			}
		}
		if oldSeen != hunk.oldCount || newSeen != hunk.newCount {
			return nil, fmt.Errorf("%s: hunk line counts differ from its header (%d/%d old, %d/%d new)", label, oldSeen, hunk.oldCount, newSeen, hunk.newCount)
		}
		expectedNewStart := len(result) - newSeen
		if newSeen > 0 {
			expectedNewStart++
		}
		if hunk.newCount > 0 && expectedNewStart != hunk.newStart {
			return nil, fmt.Errorf("%s: hunk destination offset differs from its header", label)
		}
		if noNewline && cursor != len(sourceLines) {
			return nil, fmt.Errorf("%s: no-newline marker appears before end of file", label)
		}
	}
	result = append(result, sourceLines[cursor:]...)
	return result, nil
}

// applyUnifiedDiffFile validates and applies a bundled git-style unified
// diff under repoRoot using only the Go standard library. It plans every
// file operation before writing, supports new files and renames, and rejects
// paths that would escape repoRoot.
func applyUnifiedDiffFile(repoRoot, patchPath string) (int, error) {
	data, err := os.ReadFile(patchPath)
	if err != nil {
		return 0, err
	}
	sections, err := parseUnifiedDiff(string(data))
	if err != nil {
		return 0, err
	}
	operations := []patchOperation{}
	for _, section := range sections {
		if !section.hasOld && !section.hasNew {
			return 0, fmt.Errorf("file section has no source or destination path")
		}
		label := section.newPath
		if label == "" {
			label = section.oldPath
		}
		var sourceLines []string
		if section.hasOld {
			sourceData, err := os.ReadFile(filepath.Join(repoRoot, section.oldPath))
			if err != nil {
				if section.hasNew {
					if _, statErr := os.Stat(filepath.Join(repoRoot, section.newPath)); statErr == nil {
						operations = append(operations, patchOperation{action: "already", oldPath: section.oldPath, newPath: section.newPath, hasOld: true})
						continue
					}
				}
				return 0, fmt.Errorf("%s: source file is missing: %s", label, section.oldPath)
			}
			sourceLines = splitFileLines(string(sourceData))
		}
		resultLines, err := applyDiffHunks(sourceLines, section.hunks, label)
		if err != nil {
			return 0, err
		}
		content := ""
		if len(resultLines) > 0 {
			content = strings.Join(resultLines, "\n") + "\n"
		}
		if !section.hasNew {
			operations = append(operations, patchOperation{action: "delete", oldPath: section.oldPath, hasOld: section.hasOld})
			continue
		}
		destination := filepath.Join(repoRoot, section.newPath)
		if existing, err := os.ReadFile(destination); err == nil && string(existing) == content {
			operations = append(operations, patchOperation{action: "already", oldPath: section.oldPath, newPath: section.newPath, hasOld: section.hasOld})
		} else if _, err := os.Stat(destination); err == nil && section.oldPath != section.newPath {
			return 0, fmt.Errorf("%s: destination already exists with different content", label)
		} else {
			operations = append(operations, patchOperation{action: "write", oldPath: section.oldPath, newPath: section.newPath, hasOld: section.hasOld, content: content})
		}
	}
	for _, operation := range operations {
		switch operation.action {
		case "write":
			destination := filepath.Join(repoRoot, operation.newPath)
			if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
				return 0, err
			}
			if err := os.WriteFile(destination, []byte(operation.content), 0o644); err != nil {
				return 0, err
			}
			if operation.hasOld && operation.oldPath != operation.newPath {
				if err := os.Remove(filepath.Join(repoRoot, operation.oldPath)); err != nil {
					return 0, err
				}
			}
		case "delete":
			if err := os.Remove(filepath.Join(repoRoot, operation.oldPath)); err != nil {
				return 0, err
			}
		case "already":
			continue
		}
	}
	return len(operations), nil
}

func buildBinary(workspaceDir, tempDir string) (string, error) {
	binary := filepath.Join(tempDir, "order-ledger")
	output, err := runGoCommand(workspaceDir, "build", "-o", binary, "./cmd/server")
	if err != nil {
		fmt.Print(output)
		return "", fmt.Errorf("go build failed: %w", err)
	}
	return binary, nil
}

type server struct {
	binary   string
	dataFile string
	workDir  string
	port     int
	base     string
	cmd      *exec.Cmd
	done     chan error
	out      bytes.Buffer
	client   *http.Client
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func newServer(binary, dataFile, workDir string) (*server, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	return &server{
		binary:   binary,
		dataFile: dataFile,
		workDir:  workDir,
		port:     port,
		base:     fmt.Sprintf("http://127.0.0.1:%d", port),
		client:   &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (s *server) start() error {
	env := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PORT=") || strings.HasPrefix(kv, "ORDER_LEDGER_DATA_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PORT="+strconv.Itoa(s.port))
	if s.dataFile != "" {
		env = append(env, "ORDER_LEDGER_DATA_FILE="+s.dataFile)
	}
	s.out.Reset()
	cmd := exec.Command(s.binary)
	cmd.Dir = s.workDir
	cmd.Env = env
	cmd.Stdout = &s.out
	cmd.Stderr = &s.out
	if err := cmd.Start(); err != nil {
		return err
	}
	s.cmd = cmd
	s.done = make(chan error, 1)
	go func() { s.done <- cmd.Wait() }()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-s.done:
			s.cmd = nil
			return fmt.Errorf("server exited early: %v: %s", err, s.out.String())
		default:
		}
		status, _, _, _ := s.request("GET", "/health", nil, nil)
		if status == 200 {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("server did not become healthy")
}

func (s *server) stop() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
	s.cmd = nil
}

// request drives one HTTP call. A nil body sends no payload; an empty obj
// sends "{}". Non-JSON responses are returned under the "raw" key.
func (s *server) request(method, path string, body obj, headers map[string]string) (int, map[string]string, obj, time.Duration) {
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, s.base+path, reader)
	if err != nil {
		return 0, map[string]string{}, obj{}, 0
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	started := time.Now()
	resp, err := s.client.Do(req)
	elapsed := time.Since(started)
	if err != nil {
		return 0, map[string]string{}, obj{}, elapsed
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	responseHeaders := map[string]string{}
	for k, values := range resp.Header {
		if len(values) > 0 {
			responseHeaders[strings.ToLower(k)] = values[0]
		}
	}
	payload := obj{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			payload = obj{"raw": string(raw)}
		}
	}
	return resp.StatusCode, responseHeaders, payload, elapsed
}

func fetchAllOrders(s *server) []obj {
	var orders []obj
	cursor := ""
	for {
		path := "/api/v2/orders?limit=100"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		status, _, payload, _ := s.request("GET", path, nil, nil)
		if status != 200 {
			return orders
		}
		orders = append(orders, objs(arr(payload, "orders"))...)
		cursor = str(payload, "next_cursor")
		if cursor == "" {
			return orders
		}
	}
}

func validCreate() obj {
	return obj{
		"external_ref": "EXT-NEW-100",
		"customer_ref": "CUST-NEW-100",
		"currency":     "USD",
		"items": []any{
			obj{"sku": "NOTEBOOK-A5", "quantity": 2, "unit_price_cents": 1900},
			obj{"sku": "PENCIL-SET", "quantity": 1, "unit_price_cents": 500},
		},
		"discount_cents": 300,
		"tax_bps":        825,
	}
}

type behaviorResult struct {
	passed   int
	failed   int
	failures []string
}

func runBehaviorSuite(workspaceDir, stageDir string, reportFailures bool) (behaviorResult, error) {
	passed, failed, failures = 0, 0, nil
	reportCheckFailures = reportFailures
	binary, err := buildBinary(workspaceDir, stageDir)
	if err != nil {
		return behaviorResult{}, err
	}

	srv, err := newServer(binary, filepath.Join(stageDir, "ledger.state"), workspaceDir)
	if err != nil {
		return behaviorResult{}, err
	}
	if err := srv.start(); err != nil {
		return behaviorResult{}, err
	}
	runMainSuite(srv)
	srv.stop()

	fresh, err := newServer(binary, "", workspaceDir)
	if err != nil {
		return behaviorResult{passed: passed, failed: failed, failures: append([]string(nil), failures...)}, err
	}
	if err := fresh.start(); err != nil {
		return behaviorResult{passed: passed, failed: failed, failures: append([]string(nil), failures...)}, err
	}
	runFreshSuite(fresh)
	fresh.stop()

	return behaviorResult{
		passed:   passed,
		failed:   failed,
		failures: append([]string(nil), failures...),
	}, nil
}

func prepareStage(tempDir, name string) (string, string, error) {
	stageRoot := filepath.Join(tempDir, name)
	workspaceDir := filepath.Join(stageRoot, "workspace")
	if err := copyDir(filepath.Join(root, "workspace"), workspaceDir); err != nil {
		return "", "", err
	}
	return stageRoot, workspaceDir, nil
}

func printCommandOutput(output string) {
	if strings.TrimSpace(output) == "" {
		return
	}
	fmt.Print(output)
	if !strings.HasSuffix(output, "\n") {
		fmt.Println()
	}
}

func runSolutionStage(tempDir, stageName, label, patchRel string, runVet bool) bool {
	fmt.Printf("Stage %s %s: temporary workspace with pure Go patch application\n", stageName, label)
	stageRoot, workspaceDir, err := prepareStage(tempDir, label)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s setup failed: %v\n", label, err)
		return false
	}
	fileCount, err := applyUnifiedDiffFile(stageRoot, filepath.Join(root, patchRel))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s patch failed: %v\n", label, err)
		return false
	}
	fmt.Printf("%s patch applied with pure Go parser: %d files\n", label, fileCount)

	ok := true
	if runVet {
		output, err := runGoCommand(workspaceDir, "vet", "./...")
		printCommandOutput(output)
		if err != nil {
			fmt.Printf("FAIL %s go vet\n", label)
			ok = false
		} else {
			fmt.Printf("PASS %s go vet\n", label)
		}
	}
	output, err := runGoCommand(workspaceDir, "test", "./...")
	printCommandOutput(output)
	if err != nil {
		fmt.Printf("FAIL %s go test\n", label)
		ok = false
	} else {
		fmt.Printf("PASS %s go test\n", label)
	}

	result, err := runBehaviorSuite(workspaceDir, stageRoot, true)
	fmt.Printf("%s behavior checks: %d passed, %d failed\n", label, result.passed, result.failed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s behavior suite failed to run: %v\n", label, err)
		ok = false
	}
	if result.passed != 108 || result.failed != 0 {
		fmt.Printf("FAIL %s gate: expected 108 passed, 0 failed\n", label)
		if len(result.failures) > 0 {
			fmt.Println("failed checks: " + strings.Join(result.failures, ", "))
		}
		ok = false
	} else {
		fmt.Printf("PASS %s gate: 108/108 behavior checks\n", label)
	}
	return ok
}

func runEndToEnd() int {
	before, err := snapshotTree(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	tempDir, err := os.MkdirTemp("", "order-ledger-verify-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	ok := true
	fmt.Println("Stage A baseline: unmodified workspace in temporary directory")
	stageRoot, workspaceDir, err := prepareStage(tempDir, "baseline")
	if err != nil {
		fmt.Fprintf(os.Stderr, "baseline setup failed: %v\n", err)
		ok = false
	} else {
		result, err := runBehaviorSuite(workspaceDir, stageRoot, false)
		fmt.Printf("baseline behavior checks: %d passed, %d failed\n", result.passed, result.failed)
		if err != nil {
			fmt.Fprintf(os.Stderr, "baseline behavior suite failed to run: %v\n", err)
			ok = false
		} else if result.passed == 5 && result.failed == 103 {
			fmt.Println("PASS baseline gate: expected failure reproduced")
		} else {
			fmt.Println("FAIL baseline gate: expected 5 passed, 103 failed")
			ok = false
		}
	}

	if !runSolutionStage(tempDir, "B", "reference", filepath.Join("solution", "reference.patch"), true) {
		ok = false
	}
	if !runSolutionStage(tempDir, "C", "alternative", filepath.Join("solution", "alt_impl", "alt_impl.patch"), false) {
		ok = false
	}

	if err := os.RemoveAll(tempDir); err != nil {
		fmt.Fprintf(os.Stderr, "temporary directory cleanup failed: %v\n", err)
		ok = false
	}
	after, err := snapshotTree(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		ok = false
	} else if changed := snapshotChanged(before, after); len(changed) > 0 {
		fmt.Println("FAIL original repository unchanged: " + strings.Join(changed, ", "))
		ok = false
	} else {
		fmt.Println("PASS original repository unchanged")
	}

	if !ok {
		fmt.Println("FAIL end-to-end verification")
		return 1
	}
	fmt.Println("PASS end-to-end verification: baseline expected failure, reference 108/108, alternative 108/108")
	return 0
}

func runWorkspaceOnly() int {
	tempDir, err := os.MkdirTemp("", "order-ledger-verify-workspace-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(tempDir)
	stageRoot, workspaceDir, err := prepareStage(tempDir, "workspace-only")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	verboseChecks = true
	result, err := runBehaviorSuite(workspaceDir, stageRoot, true)
	fmt.Printf("behavior checks: %d passed, %d failed\n", result.passed, result.failed)
	if len(result.failures) > 0 {
		fmt.Println("failed checks: " + strings.Join(result.failures, ", "))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if result.failed > 0 {
		return 1
	}
	return 0
}

func run(args []string) int {
	var err error
	root, err = findRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	verboseChecks = os.Getenv("ORDER_LEDGER_VERIFY_VERBOSE") == "1"
	if len(args) == 0 {
		return runEndToEnd()
	}
	if len(args) == 1 && args[0] == "--workspace-only" {
		return runWorkspaceOnly()
	}
	fmt.Fprintln(os.Stderr, "usage: verify_behavior.go [--workspace-only]")
	return 2
}

func runMainSuite(server *server) []obj {
	status, headers, payload, _ := server.request("GET", "/health", nil, map[string]string{"X-Request-ID": "verify-request-1"})
	check("health and supplied request id", status == 200 && str(payload, "status") == "ok" && payload["migrated"] == false && headers["x-request-id"] == "verify-request-1", fmt.Sprint(payload))
	status, headers, _, _ = server.request("GET", "/health", nil, nil)
	check("generated request id", status == 200 && headers["x-request-id"] != "")

	status, _, htmlPayload, _ := server.request("GET", "/", nil, nil)
	html := str(htmlPayload, "raw")
	consoleBits := []string{`id="actor"`, `id="migration-state"`, `id="preview-migration"`, `id="run-migration"`, `id="verify-ledger"`, `id="create-external"`, `id="create-customer"`, `id="create-currency"`, `id="create-sku"`, `id="create-quantity"`, `id="create-price"`, `id="create-discount"`, `id="create-tax"`, `id="create-key"`, `id="create-order"`, `id="status-filter"`, `id="currency-filter"`, `id="apply-filters"`, `id="next-page"`, `id="orders-table"`, `id="selected-order"`, `id="transition-status"`, `id="transition-reason"`, `id="apply-transition"`, `id="ledger-table"`, `id="ledger-result"`, `id="order-summary"`, `role="alert"`, "/api/v2/migrations/orders/status", "/api/v2/migrations/orders/preview", "/api/v2/migrations/orders/run", "/api/v2/orders/summary", "/api/v2/ledger/verify", "/api/v2/orders?", "/transition", "/ledger"}
	consoleOK := status == 200 && html != ""
	for _, bit := range consoleBits {
		if !strings.Contains(html, bit) {
			consoleOK = false
		}
	}
	check("operations console contract", consoleOK)

	status, _, payload, _ = server.request("GET", "/api/v1/orders", nil, nil)
	legacy := objs(arr(payload, "orders"))
	byID := map[string]obj{}
	for _, order := range legacy {
		byID[str(order, "id")] = order
	}
	check("legacy seed list", status == 200 && num(payload, "count") == 240 && len(legacy) == 240 && len(legacy) > 0 && str(legacy[0], "id") == "ORD-1001")
	check("legacy fixtures preserved", str(byID["ORD-1002"], "external_ref") == "EXT-9001" && str(byID["ORD-1003"], "status_code") == "X" && str(byID["ORD-1004"], "subtotal") == "19.995")

	status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status", nil, nil)
	check("migration status before run", status == 200 && str(payload, "state") == "not_started" && num(payload, "scanned") == 0 && len(arr(payload, "quarantine")) == 0 && isNull(payload, "completed_at"), fmt.Sprint(payload))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify", nil, nil)
	check("empty ledger verification", status == 200 && boolean(payload, "valid") && num(payload, "events") == 0 && str(payload, "head_hash") == genesis && len(payload) == 3, fmt.Sprint(payload))

	status, _, preview, _ := server.request("GET", "/api/v2/migrations/orders/preview", nil, nil)
	check("migration preview is a dry run", status == 200 && str(preview, "state") == "preview" && num(preview, "scanned") == 240 && num(preview, "migrated") == 238 && num(preview, "quarantined") == 2 && isNull(preview, "completed_at") && len(str(preview, "checksum")) == 64, fmt.Sprint(preview))
	status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status", nil, nil)
	check("migration preview does not mutate state", status == 200 && str(payload, "state") == "not_started")
	status, _, payload, _ = server.request("GET", "/api/v2/orders/summary", nil, nil)
	check("canonical summary gated before migration", status == 409 && errorCode(payload) == "MIGRATION_REQUIRED", fmt.Sprint(payload))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger", nil, nil)
	check("global ledger empty before migration", status == 200 && len(arr(payload, "events")) == 0 && num(payload, "count") == 0 && isNull(payload, "next_after_seq"), fmt.Sprint(payload))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger?limit=0", nil, nil)
	check("global ledger rejects invalid limit", status == 400 && errorCode(payload) == "INVALID_PAGINATION", fmt.Sprint(payload))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger?type=ORDER_DELETED", nil, nil)
	check("global ledger rejects unknown type", status == 400 && errorCode(payload) == "INVALID_FILTER", fmt.Sprint(payload))

	status, _, payload, _ = server.request("GET", "/api/v2/orders", nil, nil)
	check("canonical list gated before migration", status == 409 && errorCode(payload) == "MIGRATION_REQUIRED", fmt.Sprint(payload))
	createProbe := obj{"external_ref": "EXT-GATED-1", "customer_ref": "CUST-GATED", "currency": "USD", "items": []any{obj{"sku": "NOTEBOOK-A5", "quantity": 1, "unit_price_cents": 1900}}}
	status, _, payload, _ = server.request("POST", "/api/v2/orders", createProbe, map[string]string{"X-Actor": "ops", "Idempotency-Key": "gated-key-1"})
	check("canonical create gated before migration", status == 409 && errorCode(payload) == "MIGRATION_REQUIRED", fmt.Sprint(payload))

	status, _, payload, _ = server.request("POST", "/api/v2/migrations/orders/run", obj{}, nil)
	check("migration requires actor", status == 401 && errorCode(payload) == "ACTOR_REQUIRED", fmt.Sprint(payload))
	status, _, payload, _ = server.request("POST", "/api/v2/migrations/orders/run", obj{"unexpected": true}, map[string]string{"X-Actor": "ops"})
	check("migration rejects unknown fields", status == 400 && errorCode(payload) == "INVALID_JSON", fmt.Sprint(payload))

	status, _, report, _ := server.request("POST", "/api/v2/migrations/orders/run", obj{}, map[string]string{"X-Actor": "ops-migration"})
	quarantine := map[[2]string]bool{}
	for _, item := range objs(arr(report, "quarantine")) {
		quarantine[[2]string{str(item, "id"), str(item, "reason")}] = true
	}
	wantQuarantine := map[[2]string]bool{{"ORD-1002", "duplicate_external_ref"}: true, {"ORD-1003", "unknown_status"}: true}
	check("migration counts and quarantine", status == 200 && str(report, "state") == "completed" && num(report, "scanned") == 240 && num(report, "migrated") == 238 && num(report, "quarantined") == 2 && reflect.DeepEqual(quarantine, wantQuarantine), fmt.Sprint(report))
	check("migration report completion fields", report["already_completed"] == false && str(report, "completed_at") != "" && len(str(report, "checksum")) == 64)

	check("migration preview matches actual run", str(preview, "checksum") == str(report, "checksum") && num(preview, "total_cents") == num(report, "total_cents") && reflect.DeepEqual(preview["quarantine"], report["quarantine"]))
	status, _, payload, _ = server.request("GET", "/health", nil, nil)
	check("health reports migrated", status == 200 && boolean(payload, "migrated"))
	status, _, rerun, _ := server.request("POST", "/api/v2/migrations/orders/run", obj{}, map[string]string{"X-Actor": "ops-migration"})
	check("migration rerun is idempotent", status == 200 && boolean(rerun, "already_completed") && str(rerun, "checksum") == str(report, "checksum") && num(rerun, "total_cents") == num(report, "total_cents"))
	status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/preview", nil, nil)
	check("migration preview after completion", status == 200 && str(payload, "state") == "completed" && boolean(payload, "already_completed") && str(payload, "checksum") == str(report, "checksum"))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify", nil, nil)
	check("migration ledger event count", status == 200 && boolean(payload, "valid") && num(payload, "events") == 238, fmt.Sprint(payload))

	orders := fetchAllOrders(server)
	sortedOrders := append([]obj(nil), orders...)
	sort.Slice(sortedOrders, func(i, j int) bool { return str(sortedOrders[i], "id") < str(sortedOrders[j], "id") })
	lines := make([]string, 0, len(sortedOrders))
	var totalCents float64
	for _, order := range sortedOrders {
		lines = append(lines, strings.Join([]string{str(order, "id"), str(order, "external_ref"), str(order, "status"), formatNum(num(order, "total_cents")), str(order, "created_at")}, "|"))
		totalCents += num(order, "total_cents")
	}
	checksumSum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	check("migration checksum recomputes", len(orders) == 238 && hex.EncodeToString(checksumSum[:]) == str(report, "checksum"))
	_, hasTotal := report["total_cents"]
	check("migration total recomputes", len(orders) == 238 && hasTotal && totalCents == num(report, "total_cents"))

	status, _, summary, _ := server.request("GET", "/api/v2/orders/summary", nil, nil)
	expectedStatus := map[string]float64{}
	expectedCurrency := map[string]float64{}
	for _, order := range orders {
		expectedStatus[str(order, "status")]++
		expectedCurrency[str(order, "currency")]++
	}
	toCounts := func(v any) map[string]float64 {
		out := map[string]float64{}
		for k, value := range asObj(v) {
			if f, ok := value.(float64); ok {
				out[k] = f
			}
		}
		return out
	}
	check("canonical summary recomputes", status == 200 && num(summary, "total_orders") == 238 && num(summary, "total_cents") == num(report, "total_cents") && reflect.DeepEqual(toCounts(summary["by_status"]), expectedStatus) && reflect.DeepEqual(toCounts(summary["by_currency"]), expectedCurrency), fmt.Sprint(summary))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger?limit=5", nil, nil)
	firstPage := objs(arr(payload, "events"))
	status2, _, payload2, _ := server.request("GET", "/api/v2/ledger?limit=5&after_seq=5", nil, nil)
	secondPage := objs(arr(payload2, "events"))
	check("global ledger paging", status == 200 && reflect.DeepEqual(seqs(firstPage), []float64{1, 2, 3, 4, 5}) && num(payload, "next_after_seq") == 5 && status2 == 200 && reflect.DeepEqual(seqs(secondPage), []float64{6, 7, 8, 9, 10}), fmt.Sprint(payload))

	status, _, order1004, _ := server.request("GET", "/api/v2/orders/ORD-1004", nil, nil)
	items1004 := objs(arr(order1004, "items"))
	firstItemPrice := float64(0)
	if len(items1004) > 0 {
		firstItemPrice = num(items1004[0], "unit_price_cents")
	}
	check("half cent migration rounding", status == 200 && num(order1004, "subtotal_cents") == 2000 && num(order1004, "total_cents") == 2664 && firstItemPrice == 2000, fmt.Sprint(order1004))
	status, _, order1005, _ := server.request("GET", "/api/v2/orders/ORD-1005", nil, nil)
	check("timestamp normalized to UTC", status == 200 && str(order1005, "created_at") == "2026-01-06T09:30:00Z", fmt.Sprint(order1005))
	status, _, order1006, _ := server.request("GET", "/api/v2/orders/ORD-1006", nil, nil)
	check("currency normalized", status == 200 && str(order1006, "currency") == "EUR")
	for _, quarantinedID := range []string{"ORD-1002", "ORD-1003"} {
		status, _, payload, _ = server.request("GET", "/api/v2/orders/"+quarantinedID, nil, nil)
		check("quarantined "+quarantinedID+" absent from v2", status == 404 && errorCode(payload) == "ORDER_NOT_FOUND")
		status, _, payload, _ = server.request("GET", "/api/v1/orders/"+quarantinedID, nil, nil)
		check("quarantined "+quarantinedID+" absent from v1", status == 404 && errorCode(payload) == "ORDER_NOT_FOUND")
	}

	status, _, payload, _ = server.request("GET", "/api/v1/orders", nil, nil)
	legacyAfter := objs(arr(payload, "orders"))
	legacyByID := map[string]obj{}
	for _, order := range legacyAfter {
		legacyByID[str(order, "id")] = order
	}
	check("legacy list after migration", status == 200 && num(payload, "count") == 238 && str(legacyByID["ORD-1004"], "total") == "26.64" && str(legacyByID["ORD-1004"], "status_code") == "A")

	var paged []obj
	cursor := ""
	pages := 0
	for {
		path := "/api/v2/orders?limit=37"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		status, _, payload, _ = server.request("GET", path, nil, nil)
		if status != 200 {
			break
		}
		pages++
		paged = append(paged, objs(arr(payload, "orders"))...)
		cursor = str(payload, "next_cursor")
		if cursor == "" {
			break
		}
	}
	tuples := make([][2]string, 0, len(paged))
	uniqueIDs := map[string]bool{}
	for _, order := range paged {
		tuples = append(tuples, [2]string{str(order, "created_at"), str(order, "id")})
		uniqueIDs[str(order, "id")] = true
	}
	sortedTuples := append([][2]string(nil), tuples...)
	sort.Slice(sortedTuples, func(i, j int) bool {
		if sortedTuples[i][0] != sortedTuples[j][0] {
			return sortedTuples[i][0] < sortedTuples[j][0]
		}
		return sortedTuples[i][1] < sortedTuples[j][1]
	})
	check("cursor pagination is stable and complete", status == 200 && pages == 7 && len(paged) == 238 && len(uniqueIDs) == 238 && reflect.DeepEqual(tuples, sortedTuples))

	status, _, payload, _ = server.request("GET", "/api/v2/orders?status=pending&limit=100", nil, nil)
	filterOK := status == 200 && num(payload, "count") > 0
	for _, order := range objs(arr(payload, "orders")) {
		if str(order, "status") != "pending" {
			filterOK = false
		}
	}
	check("status filter", filterOK)
	status, _, payload, _ = server.request("GET", "/api/v2/orders?currency=eur&limit=100", nil, nil)
	filterOK = status == 200 && num(payload, "count") > 0
	for _, order := range objs(arr(payload, "orders")) {
		if str(order, "currency") != "EUR" {
			filterOK = false
		}
	}
	check("currency filter", filterOK)
	for _, tc := range []struct{ name, path, code string }{
		{"invalid limit rejected", "/api/v2/orders?limit=0", "INVALID_PAGINATION"},
		{"invalid cursor rejected", "/api/v2/orders?cursor=not-a-cursor", "INVALID_CURSOR"},
		{"invalid status filter rejected", "/api/v2/orders?status=waiting", "INVALID_FILTER"},
	} {
		status, _, payload, _ = server.request("GET", tc.path, nil, nil)
		check(tc.name, status == 400 && errorCode(payload) == tc.code, fmt.Sprint(payload))
	}

	status, _, payload, _ = server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"Idempotency-Key": "create-key-100"})
	check("create requires actor", status == 401 && errorCode(payload) == "ACTOR_REQUIRED")
	status, _, payload, _ = server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops"})
	check("create requires idempotency key", status == 400 && errorCode(payload) == "IDEMPOTENCY_KEY_REQUIRED")
	status, _, payload, _ = server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops", "Idempotency-Key": "short"})
	check("short idempotency key rejected", status == 400 && errorCode(payload) == "INVALID_IDEMPOTENCY_KEY")
	badUnknown := validCreate()
	badUnknown["unexpected"] = true
	status, _, payload, _ = server.request("POST", "/api/v2/orders", badUnknown, map[string]string{"X-Actor": "ops", "Idempotency-Key": "unknown-key-1"})
	check("create rejects unknown fields", status == 400 && errorCode(payload) == "INVALID_JSON")

	mutate := func(fn func(obj)) obj {
		body := validCreate()
		fn(body)
		return body
	}
	invalidBodies := []obj{
		mutate(func(b obj) { b["external_ref"] = "EXT-BAD-CUR"; b["currency"] = "GBP" }),
		mutate(func(b obj) {
			b["external_ref"] = "EXT-BAD-DUP"
			items := b["items"].([]any)
			b["items"] = []any{items[0], items[0]}
		}),
		mutate(func(b obj) { b["external_ref"] = "EXT-BAD-DISC"; b["discount_cents"] = 999999 }),
		mutate(func(b obj) { b["external_ref"] = "EXT-BAD-TAX"; b["tax_bps"] = 2001 }),
		mutate(func(b obj) {
			b["external_ref"] = "EXT-BAD-QTY"
			b["items"] = []any{obj{"sku": "NOTEBOOK-A5", "quantity": 0, "unit_price_cents": 1900}}
		}),
	}
	invalidOK := true
	for index, body := range invalidBodies {
		status, _, payload, _ = server.request("POST", "/api/v2/orders", body, map[string]string{"X-Actor": "ops", "Idempotency-Key": fmt.Sprintf("invalid-key-%d", index)})
		invalidOK = invalidOK && status == 422 && errorCode(payload) == "VALIDATION_FAILED"
	}
	check("create validation matrix", invalidOK)

	status, _, created, _ := server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
	check("canonical create pricing", status == 201 && str(created, "id") == "ORD-900001" && str(created, "status") == "pending" && num(created, "version") == 1 && num(created, "subtotal_cents") == 4300 && num(created, "tax_cents") == 330 && num(created, "shipping_cents") == 499 && num(created, "total_cents") == 4829, fmt.Sprint(created))
	status, _, replay, _ := server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
	check("idempotent replay returns original", status == 200 && str(replay, "id") == str(created, "id"))
	changed := validCreate()
	changed["discount_cents"] = 301
	status, _, payload, _ = server.request("POST", "/api/v2/orders", changed, map[string]string{"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
	check("idempotency conflict rejected", status == 409 && errorCode(payload) == "IDEMPOTENCY_CONFLICT")
	status, _, payload, _ = server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops", "Idempotency-Key": "create-key-101"})
	check("duplicate external reference rejected", status == 409 && errorCode(payload) == "EXTERNAL_REF_EXISTS")

	concurrentBody := obj{
		"external_ref": "EXT-CONCURRENT-1",
		"customer_ref": "CUST-CONCURRENT",
		"currency":     "EUR",
		"items":        []any{obj{"sku": "LINEN-TOTE", "quantity": 1, "unit_price_cents": 8000}},
	}
	statuses := make([]int, 12)
	ids := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			code, _, result, _ := server.request("POST", "/api/v2/orders", concurrentBody, map[string]string{"X-Actor": "ops", "Idempotency-Key": "concurrent-key-1"})
			mu.Lock()
			statuses[index] = code
			ids[str(result, "id")] = true
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	sort.Ints(statuses)
	wantStatuses := []int{200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 201}
	check("concurrent idempotent create", reflect.DeepEqual(statuses, wantStatuses) && len(ids) == 1, fmt.Sprint(statuses))
	concurrentID := "ORD-MISSING"
	for id := range ids {
		if id != "" {
			concurrentID = id
		}
	}
	status, _, payload, _ = server.request("GET", "/api/v2/orders/"+concurrentID+"/ledger", nil, nil)
	concurrentEvents := objs(arr(payload, "events"))
	firstType := ""
	if len(concurrentEvents) > 0 {
		firstType = str(concurrentEvents[0], "type")
	}
	check("concurrent create writes one event", status == 200 && num(payload, "count") == 1 && firstType == "ORDER_CREATED")

	orderID := str(created, "id")
	if orderID == "" {
		orderID = "ORD-MISSING"
	}
	transition := func(body obj, headers map[string]string) (int, obj) {
		code, _, result, _ := server.request("POST", "/api/v2/orders/"+orderID+"/transition", body, headers)
		return code, result
	}
	status, payload = transition(obj{"to_status": "authorized"}, map[string]string{"If-Match": "1"})
	check("transition requires actor", status == 401 && errorCode(payload) == "ACTOR_REQUIRED")
	status, payload = transition(obj{"to_status": "authorized"}, map[string]string{"X-Actor": "ops"})
	check("transition requires version", status == 428 && errorCode(payload) == "VERSION_REQUIRED")
	status, payload = transition(obj{"to_status": "authorized"}, map[string]string{"X-Actor": "ops", "If-Match": "one"})
	check("transition rejects malformed version", status == 400 && errorCode(payload) == "INVALID_VERSION")
	status, payload = transition(obj{"to_status": "authorized"}, map[string]string{"X-Actor": "ops", "If-Match": "9"})
	check("transition rejects stale version", status == 412 && errorCode(payload) == "VERSION_CONFLICT")
	status, payload = transition(obj{"to_status": "waiting"}, map[string]string{"X-Actor": "ops", "If-Match": "1"})
	check("transition rejects unknown status", status == 422 && errorCode(payload) == "VALIDATION_FAILED")
	status, payload = transition(obj{"to_status": "shipped"}, map[string]string{"X-Actor": "ops", "If-Match": "1"})
	check("pending cannot skip authorization", status == 409 && errorCode(payload) == "INVALID_TRANSITION")

	version := 1
	transitionsOK := true
	for _, target := range []string{"authorized", "shipped", "refunded"} {
		status, payload = transition(obj{"to_status": target, "reason": "checked by verifier"}, map[string]string{"X-Actor": "ops", "If-Match": strconv.Itoa(version)})
		version++
		transitionsOK = transitionsOK && status == 200 && str(payload, "status") == target && num(payload, "version") == float64(version)
	}
	check("canonical transition chain", transitionsOK)
	status, payload = transition(obj{"to_status": "pending"}, map[string]string{"X-Actor": "ops", "If-Match": strconv.Itoa(version)})
	check("terminal refund cannot reopen", status == 409 && errorCode(payload) == "INVALID_TRANSITION")

	status, _, payload, _ = server.request("GET", "/api/v2/orders/"+orderID+"/ledger", nil, nil)
	events := objs(arr(payload, "events"))
	hashesOK := true
	eventTypes := []string{}
	for _, event := range events {
		if eventHash(event) != str(event, "hash") {
			hashesOK = false
		}
		eventTypes = append(eventTypes, str(event, "type"))
	}
	eventSeqs := seqs(events)
	sortedSeqs := append([]float64(nil), eventSeqs...)
	sort.Float64s(sortedSeqs)
	check("order ledger hash chain", status == 200 && len(events) == 4 && hashesOK && reflect.DeepEqual(eventSeqs, sortedSeqs) && reflect.DeepEqual(eventTypes, []string{"ORDER_CREATED", "ORDER_TRANSITION", "ORDER_TRANSITION", "ORDER_TRANSITION"}), fmt.Sprint(events))
	status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify", nil, nil)
	check("global ledger after canonical writes", status == 200 && boolean(payload, "valid") && num(payload, "events") == 243, fmt.Sprint(payload))

	status, _, payload, _ = server.request("GET", "/api/v2/ledger?type=ORDER_CREATED&limit=100", nil, nil)
	createdEvents := objs(arr(payload, "events"))
	status2, _, payload2, _ = server.request("GET", "/api/v2/ledger?order_id="+orderID+"&limit=100", nil, nil)
	orderEvents := objs(arr(payload2, "events"))
	ledgerFiltersOK := status == 200 && len(createdEvents) == 2 && status2 == 200 && len(orderEvents) == 4
	for _, event := range createdEvents {
		if str(event, "type") != "ORDER_CREATED" {
			ledgerFiltersOK = false
		}
	}
	for _, event := range orderEvents {
		if str(event, "order_id") != orderID {
			ledgerFiltersOK = false
		}
	}
	check("global ledger filters", ledgerFiltersOK, fmt.Sprint(payload))

	legacyCreate := obj{"external_ref": "EXT-LEGACY-POST", "customer_ref": "CUST-LEGACY", "currency": "usd", "total": "80.00", "status_code": "P"}
	status, _, legacyCreated, _ := server.request("POST", "/api/v1/orders", legacyCreate, nil)
	check("legacy create after migration", status == 201 && str(legacyCreated, "status_code") == "P" && str(legacyCreated, "currency") == "USD" && str(legacyCreated, "total") == "80.00", fmt.Sprint(legacyCreated))
	legacyID := str(legacyCreated, "id")
	if legacyID == "" {
		legacyID = "ORD-MISSING"
	}
	status, _, canonicalLegacy, _ := server.request("GET", "/api/v2/orders/"+legacyID, nil, nil)
	check("legacy create visible in v2", status == 200 && str(canonicalLegacy, "status") == "pending" && num(canonicalLegacy, "total_cents") == 8000 && num(canonicalLegacy, "version") == 1)
	status, _, legacyMoved, _ := server.request("POST", "/api/v1/orders/"+legacyID+"/transition", obj{"status_code": "A"}, nil)
	status2, _, canonicalMoved, _ := server.request("GET", "/api/v2/orders/"+legacyID, nil, nil)
	check("legacy transition updates canonical state", status == 200 && str(legacyMoved, "status_code") == "A" && status2 == 200 && str(canonicalMoved, "status") == "authorized" && num(canonicalMoved, "version") == 2)
	status, _, payload, _ = server.request("GET", "/api/v2/orders/"+legacyID+"/ledger", nil, nil)
	legacyEvents := objs(arr(payload, "events"))
	legacyLedgerOK := status == 200 && num(payload, "count") == 2
	for _, event := range legacyEvents {
		if str(event, "actor") != "legacy-api" {
			legacyLedgerOK = false
		}
	}
	check("legacy writes append ledger events", legacyLedgerOK)

	legacyInvalid := []struct {
		body       obj
		wantStatus int
		wantCode   string
	}{
		{obj{"external_ref": "EXT-LEGACY-POST", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "1.00"}, 409, "EXTERNAL_REF_EXISTS"},
		{obj{"external_ref": "EXT-LEGACY-NEG", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "-1.00"}, 422, "VALIDATION_FAILED"},
		{obj{"external_ref": "EXT-LEGACY-BAD", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "1.00", "status_code": "X"}, 422, "VALIDATION_FAILED"},
	}
	legacyInvalidOK := true
	for _, tc := range legacyInvalid {
		status, _, payload, _ = server.request("POST", "/api/v1/orders", tc.body, nil)
		legacyInvalidOK = legacyInvalidOK && status == tc.wantStatus && errorCode(payload) == tc.wantCode
	}
	check("legacy create validation", legacyInvalidOK)
	status, _, payload, _ = server.request("POST", "/api/v1/orders/ORD-1007/transition", obj{"status_code": "P"}, nil)
	check("legacy invalid transition rejected", status == 409 && errorCode(payload) == "INVALID_TRANSITION")

	status, _, _, listElapsed := server.request("GET", "/api/v2/orders?limit=100", nil, nil)
	detailStarted := time.Now()
	detailOK := true
	detailOrders := orders
	if len(detailOrders) > 25 {
		detailOrders = detailOrders[:25]
	}
	for _, order := range detailOrders {
		id := str(order, "id")
		if id == "" {
			id = "ORD-MISSING"
		}
		detailStatus, _, _, _ := server.request("GET", "/api/v2/orders/"+id, nil, nil)
		detailOK = detailOK && detailStatus == 200
	}
	detailElapsed := time.Since(detailStarted)
	fmt.Printf("timing list_100_seconds=%.4f detail_25_seconds=%.4f\n", listElapsed.Seconds(), detailElapsed.Seconds())
	check("read performance smoke", status == 200 && detailOK && listElapsed < 2*time.Second && detailElapsed < 2*time.Second)

	server.stop()
	if err := server.start(); err != nil {
		check("restart keeps migration state", false, err.Error())
		check("restart keeps migration report", false, err.Error())
		check("restart keeps idempotency record", false, err.Error())
		check("restart keeps ledger", false, err.Error())
		return orders
	}
	status, _, payload, _ = server.request("GET", "/health", nil, nil)
	check("restart keeps migration state", status == 200 && boolean(payload, "migrated"))
	status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status", nil, nil)
	check("restart keeps migration report", status == 200 && str(payload, "checksum") == str(report, "checksum") && num(payload, "migrated") == 238)
	status, _, payload, _ = server.request("POST", "/api/v2/orders", validCreate(), map[string]string{"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
	check("restart keeps idempotency record", status == 200 && str(payload, "id") == orderID)
	status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify", nil, nil)
	check("restart keeps ledger", status == 200 && boolean(payload, "valid") && num(payload, "events") == 245, fmt.Sprint(payload))
	return orders
}

func runFreshSuite(fresh *server) {
	status, _, payload, _ := fresh.request("POST", "/api/v1/orders", obj{"external_ref": "EXT-9001", "customer_ref": "CUST-DUP", "currency": "USD", "total": "9.99"}, nil)
	check("legacy duplicate rejected before migration", status == 409 && errorCode(payload) == "EXTERNAL_REF_EXISTS")
	status, _, legacyPre, _ := fresh.request("POST", "/api/v1/orders", obj{"external_ref": "EXT-LEGACY-PRE", "customer_ref": "CUST-PRE", "currency": "eur", "total": "12.345", "status_code": "P", "created_at": "2026-02-01T18:00:00+08:00"}, nil)
	check("legacy create before migration", status == 201 && str(legacyPre, "total") == "12.35" && str(legacyPre, "currency") == "EUR" && str(legacyPre, "created_at") == "2026-02-01T10:00:00Z", fmt.Sprint(legacyPre))
	legacyPreID := str(legacyPre, "id")
	if legacyPreID == "" {
		legacyPreID = "ORD-MISSING"
	}
	status, _, moved, _ := fresh.request("POST", "/api/v1/orders/"+legacyPreID+"/transition", obj{"status_code": "A"}, nil)
	check("legacy transition before migration", status == 200 && str(moved, "status_code") == "A")
	status, _, payload, _ = fresh.request("POST", "/api/v1/orders/ORD-1011/transition", obj{"status_code": "A"}, nil)
	check("seed legacy transition before migration", status == 200 && str(payload, "status_code") == "A")
	status, _, payload, _ = fresh.request("POST", "/api/v1/orders/ORD-1011/transition", obj{"status_code": "P"}, nil)
	check("seed legacy invalid transition before migration", status == 409 && errorCode(payload) == "INVALID_TRANSITION")
	status, _, freshReport, _ := fresh.request("POST", "/api/v2/migrations/orders/run", obj{}, map[string]string{"X-Actor": "ops"})
	check("migration includes pre migration legacy writes", status == 200 && num(freshReport, "scanned") == 241 && num(freshReport, "migrated") == 239 && num(freshReport, "quarantined") == 2, fmt.Sprint(freshReport))
	status, _, payload, _ = fresh.request("GET", "/api/v2/orders/"+legacyPreID, nil, nil)
	check("pre migration legacy order canonicalized", status == 200 && str(payload, "status") == "authorized" && num(payload, "total_cents") == 1235 && str(payload, "currency") == "EUR")
	status, _, payload, _ = fresh.request("GET", "/api/v2/orders/ORD-1011", nil, nil)
	check("pre migration transition reflected in v2", status == 200 && str(payload, "status") == "authorized")

	allowed := map[string]map[string]bool{
		"pending":    {"authorized": true, "cancelled": true},
		"authorized": {"shipped": true, "cancelled": true, "refunded": true},
		"shipped":    {"refunded": true},
		"cancelled":  {},
		"refunded":   {},
	}
	codes := map[string]string{"pending": "P", "authorized": "A", "shipped": "S", "cancelled": "C", "refunded": "R"}
	for _, source := range []string{"pending", "authorized", "shipped", "cancelled", "refunded"} {
		for _, target := range []string{"pending", "authorized", "shipped", "cancelled", "refunded"} {
			ref := fmt.Sprintf("EXT-MATRIX-%s-%s", codes[source], codes[target])
			createStatus, _, matrixOrder, _ := fresh.request("POST", "/api/v1/orders", obj{"external_ref": ref, "customer_ref": "CUST-MATRIX", "currency": "USD", "total": "10.00", "status_code": codes[source]}, nil)
			matrixID := str(matrixOrder, "id")
			if matrixID == "" {
				matrixID = "ORD-MISSING"
			}
			moveStatus, _, movePayload, _ := fresh.request("POST", "/api/v2/orders/"+matrixID+"/transition", obj{"to_status": target}, map[string]string{"X-Actor": "matrix", "If-Match": "1"})
			var ok bool
			if allowed[source][target] {
				ok = createStatus == 201 && moveStatus == 200 && str(movePayload, "status") == target && num(movePayload, "version") == 2
			} else {
				ok = createStatus == 201 && moveStatus == 409 && errorCode(movePayload) == "INVALID_TRANSITION"
			}
			check(fmt.Sprintf("transition matrix %s to %s", source, target), ok, fmt.Sprint(movePayload))
		}
	}
}

func main() {
	os.Exit(run(os.Args[1:]))
}
