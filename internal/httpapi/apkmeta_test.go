package httpapi_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/httpapi"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

// buildSyntheticAXML constructs a valid Android Binary XML manifest with
// <manifest package="..." android:versionCode="..." android:versionName="..."/>.
func buildSyntheticAXML(utf8Pool bool, pkg string, versionCode int32, versionName string) []byte {
	pool := []string{
		"versionCode", // 0 -> resId 0x0101021b
		"versionName", // 1 -> resId 0x0101021c
		"package",     // 2 -> resId 0
		"manifest",    // 3
		pkg,           // 4
		versionName,   // 5
		"http://schemas.android.com/apk/res/android", // 6
	}

	var strData bytes.Buffer
	offsets := make([]uint32, len(pool))
	for i, s := range pool {
		offsets[i] = uint32(strData.Len())
		if utf8Pool {
			strData.WriteByte(byte(len(s)))
			strData.WriteByte(byte(len(s)))
			strData.WriteString(s)
			strData.WriteByte(0)
		} else {
			u16 := utf16.Encode([]rune(s))
			_ = binary.Write(&strData, binary.LittleEndian, uint16(len(u16)))
			for _, c := range u16 {
				_ = binary.Write(&strData, binary.LittleEndian, c)
			}
			_ = binary.Write(&strData, binary.LittleEndian, uint16(0))
		}
	}
	for strData.Len()%4 != 0 {
		strData.WriteByte(0)
	}

	var flags uint32
	if utf8Pool {
		flags = 1 << 8
	}
	spHeaderSize := uint16(28)
	stringsStart := uint32(spHeaderSize) + uint32(len(offsets)*4)
	spChunkSize := stringsStart + uint32(strData.Len())

	var sp bytes.Buffer
	_ = binary.Write(&sp, binary.LittleEndian, uint16(0x0001)) // RES_STRING_POOL_TYPE
	_ = binary.Write(&sp, binary.LittleEndian, spHeaderSize)
	_ = binary.Write(&sp, binary.LittleEndian, spChunkSize)
	_ = binary.Write(&sp, binary.LittleEndian, uint32(len(pool)))
	_ = binary.Write(&sp, binary.LittleEndian, uint32(0)) // styleCount
	_ = binary.Write(&sp, binary.LittleEndian, flags)
	_ = binary.Write(&sp, binary.LittleEndian, stringsStart)
	_ = binary.Write(&sp, binary.LittleEndian, uint32(0)) // stylesStart
	for _, off := range offsets {
		_ = binary.Write(&sp, binary.LittleEndian, off)
	}
	sp.Write(strData.Bytes())

	// Resource map chunk mapping string index 0 -> versionCode, 1 -> versionName.
	var resMap bytes.Buffer
	resIDs := []uint32{0x0101021b, 0x0101021c}
	_ = binary.Write(&resMap, binary.LittleEndian, uint16(0x0180))
	_ = binary.Write(&resMap, binary.LittleEndian, uint16(8))
	_ = binary.Write(&resMap, binary.LittleEndian, uint32(8+len(resIDs)*4))
	for _, id := range resIDs {
		_ = binary.Write(&resMap, binary.LittleEndian, id)
	}

	// Start element <manifest> with 3 attributes (20 bytes each).
	var attrs bytes.Buffer
	writeAttr := func(ns, name, rawVal int32, valType uint8, valData uint32) {
		_ = binary.Write(&attrs, binary.LittleEndian, ns)
		_ = binary.Write(&attrs, binary.LittleEndian, name)
		_ = binary.Write(&attrs, binary.LittleEndian, rawVal)
		_ = binary.Write(&attrs, binary.LittleEndian, uint16(8)) // Res_value.size
		_ = binary.Write(&attrs, binary.LittleEndian, uint8(0))  // res0
		_ = binary.Write(&attrs, binary.LittleEndian, valType)
		_ = binary.Write(&attrs, binary.LittleEndian, valData)
	}
	writeAttr(6, 0, -1, 0x10, uint32(versionCode)) // android:versionCode
	writeAttr(6, 1, 5, 0x03, 5)                    // android:versionName
	writeAttr(-1, 2, 4, 0x03, 4)                   // package

	var startEl bytes.Buffer
	startChunkSize := uint32(16 + 20 + attrs.Len())
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(0x0102)) // RES_XML_START_ELEMENT_TYPE
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(16))     // headerSize
	_ = binary.Write(&startEl, binary.LittleEndian, startChunkSize)
	_ = binary.Write(&startEl, binary.LittleEndian, uint32(1))      // lineNumber
	_ = binary.Write(&startEl, binary.LittleEndian, int32(-1))      // comment
	_ = binary.Write(&startEl, binary.LittleEndian, int32(-1))      // ns
	_ = binary.Write(&startEl, binary.LittleEndian, int32(3))       // name ("manifest")
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(20))     // attrStart
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(20))     // attrSize
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(3))      // attrCount
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(0))      // idIndex
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(0))      // classIndex
	_ = binary.Write(&startEl, binary.LittleEndian, uint16(0))      // styleIndex
	startEl.Write(attrs.Bytes())

	totalSize := uint32(8 + sp.Len() + resMap.Len() + startEl.Len())
	var root bytes.Buffer
	_ = binary.Write(&root, binary.LittleEndian, uint16(0x0003)) // RES_XML_TYPE
	_ = binary.Write(&root, binary.LittleEndian, uint16(8))
	_ = binary.Write(&root, binary.LittleEndian, totalSize)
	root.Write(sp.Bytes())
	root.Write(resMap.Bytes())
	root.Write(startEl.Bytes())
	return root.Bytes()
}

func writeSyntheticAPK(t *testing.T, path string, utf8Pool bool, versionCode int32, versionName string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(buildSyntheticAXML(utf8Pool, "com.moodlemark.app", versionCode, versionName)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestParseAPKManifestUTF8AndUTF16(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		utf8 bool
		code int32
		ver  string
	}{
		{"utf8", true, 7, "2.3.1"},
		{"utf16", false, 42, "3.0.0-rc1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".apk")
			writeSyntheticAPK(t, p, tc.utf8, tc.code, tc.ver)
			meta, err := httpapi.ParseAPKManifest(p)
			if err != nil {
				t.Fatalf("ParseAPKManifest: %v", err)
			}
			if meta.VersionCode != int(tc.code) || meta.VersionName != tc.ver || meta.PackageName != "com.moodlemark.app" {
				t.Fatalf("got %+v, want code=%d ver=%q pkg=com.moodlemark.app", meta, tc.code, tc.ver)
			}
		})
	}
}

func TestAPKInfoAutoDetectAndPolicyHotReload(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := store.LoadOrCreateKey(filepath.Join(dir, "test.key"))
	if err != nil {
		t.Fatal(err)
	}

	apkPath := filepath.Join(dir, "moodlemark-release.apk")
	writeSyntheticAPK(t, apkPath, true, 5, "2.2.0")
	policyPath := filepath.Join(dir, "update-policy.json")

	cfg := config.Config{
		DBPath:                filepath.Join(dir, "test.db"),
		APKPath:               apkPath,
		PublicURL:             "https://mark.example.test",
		Version:               "2.0.0-fallback",
		VersionCode:           2,
		MinAndroidVersionCode: 3,
		UpdateNotes:           "Initial env notes",
		UpdatePolicyFile:      policyPath,
		AndroidAppCertSHA256:  "aa:bb:cc:dd",
		SessionFreshness:      time.Hour,
		KeepAliveWindow:       2 * time.Hour,
		MarkDeadline:          30 * time.Second,
		LoginTimeout:          5 * time.Second,
		OpenTimeout:           5 * time.Second,
		SubmitTimeout:         5 * time.Second,
		TokenTTL:              24 * time.Hour,
		AllowPrivateMoodles:   true,
		DisableRateLimit:      true,
	}
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := sessions.NewManager(client, cfg.SessionFreshness, cfg.KeepAliveWindow, cfg.LoginTimeout)
	svc := att.New(cfg, st, key, mgr, client)
	srv := httptest.NewServer(httpapi.New(cfg, st, key, svc))
	t.Cleanup(srv.Close)

	// 1. Auto-detected from APK manifest + env policy defaults.
	code, info, _ := doJSON(t, srv, "GET", "/api/apk/info", "", nil)
	if code != http.StatusOK {
		t.Fatalf("apk info = %d %+v", code, info)
	}
	if int(info["version_code"].(float64)) != 5 || info["version_name"] != "2.2.0" || info["version"] != "2.2.0" {
		t.Fatalf("expected auto-parsed APK version 2.2.0 (5), got %+v", info)
	}
	if int(info["min_version_code"].(float64)) != 3 || info["release_notes"] != "Initial env notes" {
		t.Fatalf("expected env policy defaults, got %+v", info)
	}
	if info["download_url"] != "/moodlemark.apk" {
		t.Fatalf("unexpected download_url: %+v", info)
	}

	// 2. Hot-reloaded update-policy.json overrides min_version_code and release_notes without restart.
	policyJSON, _ := json.Marshal(map[string]any{
		"min_version_code": 4,
		"release_notes":    "Critical security fix & account sharing",
	})
	if err := os.WriteFile(policyPath, policyJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	code, info2, _ := doJSON(t, srv, "GET", "/api/apk/info", "", nil)
	if code != http.StatusOK || int(info2["min_version_code"].(float64)) != 4 || info2["release_notes"] != "Critical security fix & account sharing" {
		t.Fatalf("expected hot-reloaded policy override, got %d %+v", code, info2)
	}

	// 3. assetlinks.json returns configured SHA-256 fingerprint.
	resp, err := http.Get(srv.URL + "/.well-known/assetlinks.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("assetlinks status = %d", resp.StatusCode)
	}
	var links []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&links); err != nil || len(links) != 1 {
		t.Fatalf("invalid assetlinks body: %v %+v", err, links)
	}
	target := links[0]["target"].(map[string]any)
	fps := target["sha256_cert_fingerprints"].([]any)
	if target["package_name"] != "com.moodlemark.app" || len(fps) != 1 || fps[0] != "AA:BB:CC:DD" {
		t.Fatalf("unexpected assetlinks target: %+v", target)
	}
}
