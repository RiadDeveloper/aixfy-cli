package resolver

// Regression tests for the final-round audit (2026-11-23), slice
// ANALYZER + RESOLVER: CacheBox cross-process behaviour.

import "testing"

// Two CacheBox handles on the same file (two processes — watch mode
// + a manual build) must not lose each other's Put/PutAll entries:
// the old save overwrote the file with the handle's stale in-memory
// map, so the second writer silently dropped the first writer's
// entries.
func TestFinalResolverCacheBoxConcurrentPuts(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.PutAll(map[string]Artifact{"com.example:aaa:1.0": {Coordinate: "com.example:aaa:1.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.PutAll(map[string]Artifact{"com.example:bbb:2.0": {Coordinate: "com.example:bbb:2.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("aaa entry lost by concurrent PutAll")
	}
	if got, _ := c.Get("com.example:bbb:2.0"); got == nil {
		t.Errorf("bbb entry lost by concurrent PutAll")
	}
	// The second handle's in-memory view picks the merge up too.
	if got, _ := b.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("second handle does not see the first handle's entry after its own save")
	}
}

// A merged save must not resurrect keys a concurrent Retain
// deleted: only keys this handle itself wrote are overlaid on the
// on-disk state, never keys it merely loaded.
func TestFinalResolverCacheBoxMergeKeepsRetain(t *testing.T) {
	dir := t.TempDir()
	seed, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.PutAll(map[string]Artifact{
		"com.example:aaa:1.0": {Coordinate: "com.example:aaa:1.0", Packaging: "jar"},
		"com.example:old:1.0": {Coordinate: "com.example:old:1.0", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	// A opens before the Retain, so its in-memory map still holds
	// "old"; B prunes it; A then adds a new entry.
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Retain(map[string]bool{"com.example:aaa:1.0": true}); err != nil {
		t.Fatal(err)
	}
	if err := a.PutAll(map[string]Artifact{"com.example:ccc:1.0": {Coordinate: "com.example:ccc:1.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:old:1.0"); got != nil {
		t.Errorf("merged save resurrected the key a concurrent Retain deleted")
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("aaa entry lost")
	}
	if got, _ := c.Get("com.example:ccc:1.0"); got == nil {
		t.Errorf("ccc entry lost")
	}
}

// --- Maven <activeByDefault> (final round) ---

// profilePom builds a POM whose profiles are a default profile
// (activeByDefault, dependency default-dep) and a conditional
// profile (property mytest=yes, dependency cond-dep). The property
// is deliberately NOT defined in the POM's own <properties>:
// Maven's <property> activation only looks at user/system
// properties, never the POM's own properties — defining it in the
// POM would pin the old wrong behaviour (D-P1-3). Callers that
// want the condition to hold set it in the environment instead.
func profilePom() *Pom {
	xml := `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId><artifactId>prof</artifactId><version>1.0</version>
  <profiles>
    <profile><id>default</id>
      <activation><activeByDefault>true</activeByDefault></activation>
      <dependencies><dependency>
        <groupId>com.example</groupId><artifactId>default-dep</artifactId><version>1.0</version>
      </dependency></dependencies>
    </profile>
    <profile><id>cond</id>
      <activation><property><name>mytest</name><value>yes</value></property></activation>
      <dependencies><dependency>
        <groupId>com.example</groupId><artifactId>cond-dep</artifactId><version>1.0</version>
      </dependency></dependencies>
    </profile>
  </profiles>
</project>`
	pom, err := ParsePom([]byte(xml))
	if err != nil {
		panic(err)
	}
	return pom
}

func pomHasDep(pom *Pom, artifact string) bool {
	for _, d := range pom.Dependencies {
		if d.ArtifactID == artifact {
			return true
		}
	}
	return false
}

// Maven's DefaultProfileSelector: an <activeByDefault> profile
// activates only when no other profile in the POM activated. When
// the conditional profile's condition holds, only its dependency
// may be merged — the default profile's dependency used to leak in.
func TestFinalResolverActiveByDefaultYieldsToConditional(t *testing.T) {
	// The property comes from the environment (a user/system
	// property, as Maven requires) — never from the POM's own
	// <properties> (D-P1-3).
	t.Setenv("mytest", "yes")
	pom := profilePom()
	pom.applyActivatedProfiles("")
	if !pomHasDep(pom, "cond-dep") {
		t.Errorf("conditional profile's dependency missing")
	}
	if pomHasDep(pom, "default-dep") {
		t.Errorf("activeByDefault profile's dependency merged even though another profile activated (Maven would not include it)")
	}
}

// With nothing else active, the <activeByDefault> profile applies.
func TestFinalResolverActiveByDefaultAppliesWhenAlone(t *testing.T) {
	pom := profilePom()
	pom.applyActivatedProfiles("")
	if !pomHasDep(pom, "default-dep") {
		t.Errorf("activeByDefault profile's dependency missing when no other profile is active")
	}
	if pomHasDep(pom, "cond-dep") {
		t.Errorf("conditional profile's dependency merged even though its condition did not hold")
	}
}

// Maven ComparableVersion canonical orderings (final round):
func TestFinalResolverVersionOrdering(t *testing.T) {
	// Each pair must satisfy LessThan in order (from Maven's
	// ComparableVersionTest / maven-versioning docs).
	ordered := [][]string{
		{"1-alpha1", "1-alpha2"},
		{"1-alpha1", "1-beta1"},
		{"1.0-alpha-1", "1.0"},
		{"1.0-alpha", "1.0-beta"},
		{"1.0-beta", "1.0-milestone"},
		{"1.0-milestone", "1.0-rc"},
		{"1.0-rc", "1.0-SNAPSHOT"},
		{"1.0-SNAPSHOT", "1.0"},
		{"1.0", "1.0-sp"},
		{"1.0-1", "1.0-2"},
		{"1.0", "1.1"},
		{"1.0.1", "1.1"},
		{"2.0", "10.0"},
		{"1.0-alpha1", "1.0-alpha.1"},
		{"1.0.0", "1.0.1"},
		{"1.0-SNAPSHOT", "1.0-sp"},
	}
	for _, p := range ordered {
		a, b := ParseMavenVersion(p[0]), ParseMavenVersion(p[1])
		if !a.LessThan(b) {
			t.Errorf("want %s < %s (canonical %q vs %q)", p[0], p[1], a.Canonical, b.Canonical)
		}
	}
	equal := [][]string{
		{"1.0", "1.0.0"},
		{"1.0-alpha-1", "1.0-a1"},
		{"1.0-ga", "1.0"},
		{"1.0-final", "1.0"},
		{"1.0.0.0", "1.0"},
		{"1.0-a1", "1.0-alpha-1"},
		{"1.0-cr1", "1.0-rc1"},
	}
	for _, p := range equal {
		a, b := ParseMavenVersion(p[0]), ParseMavenVersion(p[1])
		if !a.Equal(b) {
			t.Errorf("want %s == %s (canonical %q vs %q)", p[0], p[1], a.Canonical, b.Canonical)
		}
	}
}
