package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Missing local deps/ file self-heal (2026-12-25, phone report:
// cloned OfflineTranslate listed translate-17.0.3.aar in aixfy.yml
// but the clone carried no deps/ file, so the build died at
// Prepare). A cloned/migrated project often lists a local file the
// author never committed. When the filename parses as
// artifact-version.jar/.aar, look the artifact up: known Google
// Maven groups (ML Kit, GMS, Firebase, Material, Play — the usual
// source of a bare .aar listing) are probed directly, and Maven
// Central is searched by artifact+version; a single unambiguous
// match is downloaded into deps/ and the build continues. No match
// or any network failure keeps the loud error, now naming what was
// tried and the coordinate form as the manual fix.

var (
	googleMavenBase  = "https://dl.google.com/dl/android/maven2"
	mavenCentralBase = "https://repo1.maven.org/maven2"
	mavenSearchBase  = "https://search.maven.org/solrsearch/select"
)

var googleCandidateGroups = []string{
	"com.google.mlkit",
	"com.google.android.gms",
	"com.google.firebase",
	"com.google.android.material",
	"com.google.android.play",
	"com.google.android.ump",
}

var localDepNameRe = regexp.MustCompile(`^(.+)-([0-9][0-9A-Za-z.\-]*)\.(jar|aar)$`)

func parseLocalDepName(norm string) (artifact, version, ext string, ok bool) {
	m := localDepNameRe.FindStringSubmatch(filepath.Base(norm))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

func mavenPath(group, artifact, version, file string) string {
	return strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + file
}

var healHTTPClient = &http.Client{Timeout: 60 * time.Second}

// fetchToDeps downloads url into dest atomically, requiring a zip
// payload (jar/aar are zips) so an HTML error page never lands in
// deps/ dressed as a library.
func fetchToDeps(rawURL, dest string) error {
	resp, err := healHTTPClient.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp := dest + ".aixfy-part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	head := make([]byte, 2)
	n, err := io.ReadFull(resp.Body, head)
	if err != nil || n < 2 || head[0] != 'P' || head[1] != 'K' {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("downloaded file is not a jar/aar archive")
	}
	if _, err := f.Write(head); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// healMissingLocalDep tries to restore one missing deps/ file.
// Returns the coordinate it fetched, or "" when nothing matched.
func healMissingLocalDep(norm, dest string) string {
	artifact, version, _, ok := parseLocalDepName(norm)
	if !ok {
		return ""
	}
	file := filepath.Base(norm)
	for _, group := range googleCandidateGroups {
		u := googleMavenBase + "/" + mavenPath(group, artifact, version, file)
		if err := fetchToDeps(u, dest); err == nil {
			return group + ":" + artifact + ":" + version
		}
	}
	// Maven Central search by artifact + version; only an
	// unambiguous single-group match is fetched.
	q := fmt.Sprintf(`a:"%s" AND v:"%s"`, artifact, version)
	searchURL := mavenSearchBase + "?q=" + url.QueryEscape(q) + "&rows=20&wt=json"
	resp, err := healHTTPClient.Get(searchURL)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var parsed struct {
		Response struct {
			Docs []struct {
				G string `json:"g"`
				A string `json:"a"`
				V string `json:"v"`
				P string `json:"p"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return ""
	}
	groups := map[string]bool{}
	for _, d := range parsed.Response.Docs {
		if d.A == artifact && d.V == version {
			groups[d.G] = true
		}
	}
	if len(groups) != 1 {
		return ""
	}
	for group := range groups {
		u := mavenCentralBase + "/" + mavenPath(group, artifact, version, file)
		if err := fetchToDeps(u, dest); err == nil {
			return group + ":" + artifact + ":" + version
		}
	}
	return ""
}
