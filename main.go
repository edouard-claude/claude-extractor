// claude-export: dump raw JSON of all claude.ai projects and conversations
// using rod driving the OS-installed Chrome with a persistent profile.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
)

const apiBase = "https://claude.ai/api"

type fetchResult struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type org struct {
	UUID         string   `json:"uuid"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
}

func (o org) hasChat() bool {
	return slices.Contains(o.Capabilities, "chat")
}

type project struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

type fileAsset struct {
	URL string `json:"url"`
}

// fileMeta is a binary file referenced by a chat message (files / files_v2).
type fileMeta struct {
	FileKind       string     `json:"file_kind"`
	FileUUID       string     `json:"file_uuid"`
	FileName       string     `json:"file_name"`
	DocumentAsset  *fileAsset `json:"document_asset"`
	PreviewAsset   *fileAsset `json:"preview_asset"`
	ThumbnailAsset *fileAsset `json:"thumbnail_asset"`
	PreviewURL     string     `json:"preview_url"`
	ThumbnailURL   string     `json:"thumbnail_url"`
}

// bestURL picks the highest-fidelity asset: original document, then preview,
// then thumbnail as a last resort.
func (f fileMeta) bestURL() string {
	switch {
	case f.DocumentAsset != nil && f.DocumentAsset.URL != "":
		return f.DocumentAsset.URL
	case f.PreviewURL != "":
		return f.PreviewURL
	case f.PreviewAsset != nil && f.PreviewAsset.URL != "":
		return f.PreviewAsset.URL
	case f.ThumbnailURL != "":
		return f.ThumbnailURL
	case f.ThumbnailAsset != nil && f.ThumbnailAsset.URL != "":
		return f.ThumbnailAsset.URL
	}
	return ""
}

type conversation struct {
	UUID        string  `json:"uuid"`
	Name        string  `json:"name"`
	ProjectUUID *string `json:"project_uuid"`
	UpdatedAt   string  `json:"updated_at"`
}

func main() {
	var (
		outDir     = flag.String("out", "./claude-export", "output directory")
		profileDir = flag.String("profile", defaultProfileDir(), "chrome user-data-dir (persistent session)")
		chromeBin  = flag.String("chrome", "", "chrome binary path (auto-detected if empty)")
		pause      = flag.Duration("pause", 400*time.Millisecond, "delay between API calls")
		isolated   = flag.Bool("isolated", false, "use an empty dedicated profile instead of a clone of your real Chrome profile")
	)
	flag.Parse()

	bin := *chromeBin
	var err error
	if bin == "" {
		bin, err = findChrome()
		if err != nil {
			fatal(err)
		}
	}
	fmt.Println("chrome:", bin)

	if !*isolated {
		// Chrome >=136 silently refuses remote debugging on the default
		// user-data-dir, so the real profile cannot be driven directly
		// (launcher.NewUserMode hangs forever). Instead, clone the real
		// profile (APFS copy-on-write: instant, no real disk cost) and drive
		// the clone: same Chrome binary, same extensions/bookmarks, same
		// claude.ai session — and the user's own Chrome can stay open.
		fmt.Println("cloning your Chrome profile (copy-on-write)...")
		if err := cloneRealProfile(*profileDir); err != nil {
			fatal(fmt.Errorf("%w (ou utilisez --isolated pour un profil vide dédié)", err))
		}
	}

	// Launch like a real user's browser: launcher.NewUserMode carries none of
	// the automation flags that launcher.New injects — --use-mock-keychain
	// breaks decryption of the cloned profile's cookies (instant logout) and
	// --enable-automation is what makes Google refuse sign-ins. The
	// non-default user-data-dir keeps Chrome >=136 happy about the debug port.
	u, err := launcher.NewUserMode().
		Bin(bin).
		UserDataDir(*profileDir).
		Leakless(false).
		Launch()
	if err != nil {
		fatal(err)
	}

	browser := rod.New().ControlURL(u).MustConnect()
	defer browser.MustClose()

	page := browser.MustPage("https://claude.ai")
	page.MustWaitLoad()

	// Wait until logged in: /api/organizations returns 200 once authenticated.
	fmt.Println("waiting for claude.ai session (log in in the browser window if needed)...")
	var orgs []org
	if err := waitAuth(page, &orgs); err != nil {
		fatal(err)
	}
	var chatOrgs []org
	for _, o := range orgs {
		fmt.Printf("org: %s (%s) capabilities=%s\n", o.Name, o.UUID, strings.Join(o.Capabilities, ","))
		if o.hasChat() {
			chatOrgs = append(chatOrgs, o)
		}
	}
	if len(chatOrgs) == 0 {
		fatal(fmt.Errorf("no organization with chat capability among %d orgs", len(orgs)))
	}

	for _, o := range chatOrgs {
		dir := *outDir
		if len(chatOrgs) > 1 {
			dir = filepath.Join(*outDir, slug(o.Name)+"_"+short(o.UUID))
		}
		fmt.Printf("exporting org %q -> %s\n", o.Name, dir)
		if err := exportOrg(page, o.UUID, dir, *pause); err != nil {
			fmt.Fprintf(os.Stderr, "warn: org %s: %v\n", o.Name, err)
		}
	}

	fmt.Println("done:", *outDir)
}

func exportOrg(page *rod.Page, orgUUID, outDir string, pause time.Duration) error {
	// 1. All projects (raw dump + parsed).
	rawProjects, err := apiGet(page, "/organizations/"+orgUUID+"/projects")
	if err != nil {
		return err
	}
	mustWrite(filepath.Join(outDir, "_raw", "projects.json"), rawProjects)

	var projects []project
	if err := json.Unmarshal([]byte(rawProjects), &projects); err != nil {
		return fmt.Errorf("parse projects: %w", err)
	}
	fmt.Printf("projects: %d\n", len(projects))

	projectDirs := map[string]string{} // uuid -> dir
	for _, p := range projects {
		dir := filepath.Join(outDir, "projects", slug(p.Name)+"_"+short(p.UUID))
		projectDirs[p.UUID] = dir

		// Project knowledge docs, raw.
		rawDocs, err := apiGet(page, "/organizations/"+orgUUID+"/projects/"+p.UUID+"/docs")
		if err != nil {
			fmt.Fprintf(os.Stderr, "warn: docs %s: %v\n", p.Name, err)
			continue
		}
		mustWrite(filepath.Join(dir, "docs.json"), rawDocs)
		time.Sleep(pause)
	}

	// 2. All conversations, paginated, raw pages kept.
	convs, err := listAllConversations(page, orgUUID, outDir, pause)
	if err != nil {
		return err
	}
	fmt.Printf("conversations: %d\n", len(convs))

	// 3. Full raw dump of each conversation, grouped by project.
	for i, c := range convs {
		dir := filepath.Join(outDir, "no-project")
		if c.ProjectUUID != nil {
			if d, ok := projectDirs[*c.ProjectUUID]; ok {
				dir = d
			} else {
				dir = filepath.Join(outDir, "projects", "unknown_"+short(*c.ProjectUUID))
			}
		}
		dest := filepath.Join(dir, "conversations", slug(c.Name)+"_"+short(c.UUID)+".json")
		if _, err := os.Stat(dest); err == nil {
			continue // incremental: already dumped
		}

		path := "/organizations/" + orgUUID + "/chat_conversations/" + c.UUID +
			"?tree=True&rendering_mode=messages&render_all_tools=true"
		raw, err := apiGet(page, path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warn: conv %s: %v\n", c.UUID, err)
			continue
		}
		mustWrite(dest, raw)
		fmt.Printf("[%d/%d] %s\n", i+1, len(convs), c.Name)
		time.Sleep(pause)
	}

	// 4. Binary files (pdf, images, blobs) referenced by the dumped
	// conversations, saved next to them in <project>/files/.
	return downloadFiles(page, outDir, pause)
}

// downloadFiles walks the dumped conversation JSONs, collects every referenced
// binary file and downloads the missing ones through the authenticated page.
func downloadFiles(page *rod.Page, outDir string, pause time.Duration) error {
	type job struct {
		meta fileMeta
		dest string
	}
	var jobs []job
	seen := map[string]bool{}
	walkErr := filepath.WalkDir(outDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() ||
			filepath.Base(filepath.Dir(p)) != "conversations" || !strings.HasSuffix(p, ".json") {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var conv struct {
			ChatMessages []struct {
				Files   []fileMeta `json:"files"`
				FilesV2 []fileMeta `json:"files_v2"`
			} `json:"chat_messages"`
		}
		if err := json.Unmarshal(raw, &conv); err != nil {
			fmt.Fprintf(os.Stderr, "warn: parse %s: %v\n", p, err)
			return nil
		}
		filesDir := filepath.Join(filepath.Dir(filepath.Dir(p)), "files")
		for _, m := range conv.ChatMessages {
			for _, f := range append(m.Files, m.FilesV2...) {
				if f.FileUUID == "" || seen[f.FileUUID] {
					continue
				}
				seen[f.FileUUID] = true
				dest := filepath.Join(filesDir, short(f.FileUUID)+"_"+slug(f.FileName))
				jobs = append(jobs, job{f, dest})
			}
		}
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	fmt.Printf("files: %d referenced\n", len(jobs))

	for i, j := range jobs {
		if _, err := os.Stat(j.dest); err == nil {
			continue // incremental: already downloaded
		}
		url := j.meta.bestURL()
		if url == "" {
			fmt.Fprintf(os.Stderr, "warn: file %s (%s): no downloadable asset\n", j.meta.FileName, j.meta.FileKind)
			continue
		}
		data, err := apiGetBinary(page, url)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warn: file %s: %v\n", j.meta.FileName, err)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(j.dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(j.dest, data, 0o644); err != nil {
			return err
		}
		fmt.Printf("[file %d/%d] %s (%d bytes)\n", i+1, len(jobs), j.meta.FileName, len(data))
		time.Sleep(pause)
	}
	return nil
}

// apiGet runs fetch() inside the claude.ai page: same-origin, cookies attached.
func apiGet(page *rod.Page, path string) (string, error) {
	res, err := page.Eval(`async (path) => {
		const r = await fetch("https://claude.ai/api" + path, {
			headers: { "accept": "application/json" },
		});
		return { status: r.status, body: await r.text() };
	}`, path)
	if err != nil {
		return "", err
	}
	var fr fetchResult
	if err := res.Value.Unmarshal(&fr); err != nil {
		return "", err
	}
	if fr.Status != 200 {
		return "", fmt.Errorf("GET %s: HTTP %d", path, fr.Status)
	}
	return fr.Body, nil
}

// apiGetBinary downloads a binary asset through the claude.ai page (cookies
// attached), transported as base64 since Eval results must be JSON.
func apiGetBinary(page *rod.Page, url string) ([]byte, error) {
	res, err := page.Eval(`async (url) => {
		const r = await fetch(url.startsWith("http") ? url : "https://claude.ai" + url);
		if (r.status !== 200) return { status: r.status, b64: "" };
		const buf = new Uint8Array(await r.arrayBuffer());
		let s = "";
		for (let i = 0; i < buf.length; i += 0x8000) {
			s += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
		}
		return { status: r.status, b64: btoa(s) };
	}`, url)
	if err != nil {
		return nil, err
	}
	var out struct {
		Status int    `json:"status"`
		B64    string `json:"b64"`
	}
	if err := res.Value.Unmarshal(&out); err != nil {
		return nil, err
	}
	if out.Status != 200 {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, out.Status)
	}
	return base64.StdEncoding.DecodeString(out.B64)
}

func waitAuth(page *rod.Page, orgs *[]org) error {
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		raw, err := apiGet(page, "/organizations")
		if err == nil {
			if jErr := json.Unmarshal([]byte(raw), orgs); jErr == nil && len(*orgs) > 0 {
				return nil
			}
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("not authenticated after 5min")
}

func listAllConversations(page *rod.Page, orgUUID, outDir string, pause time.Duration) ([]conversation, error) {
	var all []conversation
	const limit = 100
	for offset, pageN := 0, 0; ; offset, pageN = offset+limit, pageN+1 {
		path := fmt.Sprintf("/organizations/%s/chat_conversations?limit=%d&offset=%d", orgUUID, limit, offset)
		raw, err := apiGet(page, path)
		if err != nil {
			return nil, err
		}
		mustWrite(filepath.Join(outDir, "_raw", fmt.Sprintf("conversations_page_%03d.json", pageN)), raw)

		var batch []conversation
		if err := json.Unmarshal([]byte(raw), &batch); err != nil {
			return nil, fmt.Errorf("parse conversations page %d: %w", pageN, err)
		}
		all = append(all, batch...)
		if len(batch) < limit {
			return all, nil
		}
		time.Sleep(pause)
	}
}

func findChrome() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	case "windows":
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		}
	default: // linux
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(name); err == nil {
				return p, nil
			}
		}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("chrome not found; use --chrome /path/to/chrome")
}

// cloneRealProfile replaces dst with a copy-on-write clone of the user's real
// Chrome user-data-dir. Chrome >=136 bans remote debugging on the default
// profile dir, so a clone is the only way to drive the OS Chrome with the
// user's existing sessions.
func cloneRealProfile(dst string) error {
	src := realChromeUserDataDir()
	if _, err := os.Stat(filepath.Join(src, "Default")); err != nil {
		return fmt.Errorf("profil Chrome introuvable dans %s: %w", src, err)
	}
	marker := filepath.Join(dst, ".claude-export-clone")
	if _, err := os.Stat(dst); err == nil {
		if _, err := os.Stat(marker); err != nil {
			return fmt.Errorf("%s existe mais n'est pas un clone de profil; supprimez-le ou passez --profile", dst)
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	// -c uses clonefile(2) on APFS; Chrome may churn files mid-copy, so only
	// require that the session databases actually landed.
	args := []string{"-Rc", src, dst}
	if runtime.GOOS != "darwin" {
		args = []string{"-a", src, dst}
	}
	out, _ := exec.Command("cp", args...).CombinedOutput()
	if _, err := os.Stat(filepath.Join(dst, "Default", "Cookies")); err != nil {
		return fmt.Errorf("clonage du profil échoué: %v: %s", err, out)
	}
	// The clone inherits the running Chrome's singleton lock; drop it.
	for _, f := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		os.Remove(filepath.Join(dst, f))
	}
	return os.WriteFile(marker, []byte("clone of "+src+"\n"), 0o644)
}

func realChromeUserDataDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Google", "Chrome")
	case "windows":
		return filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "User Data")
	default:
		return filepath.Join(home, ".config", "google-chrome")
	}
}

func defaultProfileDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".claude-export-profile"
	}
	return filepath.Join(home, ".claude-export-profile")
}

var slugRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func slug(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		s = "untitled"
	}
	s = slugRe.ReplaceAllString(s, "-")
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.Trim(s, "-")
}

func short(uuid string) string {
	if len(uuid) >= 8 {
		return uuid[:8]
	}
	return uuid
}

func mustWrite(path, content string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
