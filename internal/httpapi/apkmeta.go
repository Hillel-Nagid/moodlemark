package httpapi

import (
	"archive/zip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Android Binary XML (AXML) chunk types and attribute constants.
const (
	resStringPoolType     uint16 = 0x0001
	resXMLType            uint16 = 0x0003
	resXMLStartElement    uint16 = 0x0102
	resXMLResourceMapType uint16 = 0x0180

	stringPoolUTF8Flag uint32 = 1 << 8

	resAttrVersionCode      uint32 = 0x0101021b
	resAttrVersionName      uint32 = 0x0101021c
	resAttrVersionCodeMajor uint32 = 0x01010576

	resTypeString uint8 = 0x03
	resTypeIntDec uint8 = 0x10
	resTypeIntHex uint8 = 0x11
)

type apkManifestMeta struct {
	VersionCode int
	VersionName string
	PackageName string
}

// ParseAPKManifest extracts android:versionCode, android:versionName, and package
// directly from an Android APK's binary AndroidManifest.xml without external tools.
func ParseAPKManifest(apkPath string) (apkManifestMeta, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return apkManifestMeta{}, err
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.Name != "AndroidManifest.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return apkManifestMeta{}, err
		}
		// Manifest XML files are small (typically a few KB); cap at 4 MiB defensively.
		data, err := io.ReadAll(io.LimitReader(rc, 4<<20))
		_ = rc.Close()
		if err != nil {
			return apkManifestMeta{}, err
		}
		return ParseBinaryAndroidManifest(data)
	}
	return apkManifestMeta{}, errors.New("AndroidManifest.xml not found in APK")
}

// ParseBinaryAndroidManifest parses Android binary XML (AXML) bytes to extract
// the <manifest> element's versionCode, versionName, and package attributes.
func ParseBinaryAndroidManifest(data []byte) (apkManifestMeta, error) {
	if len(data) < 8 {
		return apkManifestMeta{}, errors.New("binary manifest too short")
	}
	rootType := binary.LittleEndian.Uint16(data[0:2])
	rootHeaderSize := int(binary.LittleEndian.Uint16(data[2:4]))
	rootSize := int(binary.LittleEndian.Uint32(data[4:8]))
	if rootType != resXMLType || rootHeaderSize < 8 || rootHeaderSize > len(data) {
		return apkManifestMeta{}, fmt.Errorf("invalid AXML header (type=0x%x)", rootType)
	}
	end := len(data)
	if rootSize > 0 && rootSize < end {
		end = rootSize
	}

	var stringsPool []string
	var resMap []uint32

	offset := rootHeaderSize
	for offset+8 <= end {
		chunkType := binary.LittleEndian.Uint16(data[offset : offset+2])
		headerSize := int(binary.LittleEndian.Uint16(data[offset+2 : offset+4]))
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		if headerSize < 8 || chunkSize < headerSize || offset+chunkSize > end {
			break
		}
		chunk := data[offset : offset+chunkSize]

		switch chunkType {
		case resStringPoolType:
			pool, err := parseAXMLStringPool(chunk, headerSize)
			if err != nil {
				return apkManifestMeta{}, err
			}
			stringsPool = pool

		case resXMLResourceMapType:
			body := chunk[headerSize:]
			count := len(body) / 4
			resMap = make([]uint32, count)
			for i := 0; i < count; i++ {
				resMap[i] = binary.LittleEndian.Uint32(body[i*4 : i*4+4])
			}

		case resXMLStartElement:
			meta, found, err := parseAXMLManifestStartElement(chunk, headerSize, stringsPool, resMap)
			if err != nil {
				return apkManifestMeta{}, err
			}
			if found {
				return meta, nil
			}
		}
		offset += chunkSize
	}
	return apkManifestMeta{}, errors.New("<manifest> element not found in binary AndroidManifest.xml")
}

func parseAXMLStringPool(chunk []byte, headerSize int) ([]string, error) {
	if len(chunk) < 28 || headerSize < 28 {
		return nil, errors.New("string pool header too short")
	}
	stringCount := int(binary.LittleEndian.Uint32(chunk[8:12]))
	flags := binary.LittleEndian.Uint32(chunk[16:20])
	stringsStart := int(binary.LittleEndian.Uint32(chunk[20:24]))
	isUTF8 := (flags & stringPoolUTF8Flag) != 0

	if stringCount < 0 || headerSize+stringCount*4 > len(chunk) {
		return nil, errors.New("string pool offset table out of bounds")
	}
	if stringsStart < headerSize || stringsStart > len(chunk) {
		return nil, errors.New("string pool data start out of bounds")
	}

	out := make([]string, stringCount)
	for i := 0; i < stringCount; i++ {
		relOff := int(binary.LittleEndian.Uint32(chunk[headerSize+i*4 : headerSize+i*4+4]))
		pos := stringsStart + relOff
		if pos < stringsStart || pos >= len(chunk) {
			continue
		}
		if isUTF8 {
			// Skip UTF-16 length (1 or 2 bytes).
			_, n1 := readAXMLUTF8Len(chunk[pos:])
			pos += n1
			if pos >= len(chunk) {
				continue
			}
			byteLen, n2 := readAXMLUTF8Len(chunk[pos:])
			pos += n2
			if pos+byteLen > len(chunk) {
				continue
			}
			out[i] = string(chunk[pos : pos+byteLen])
		} else {
			charLen, n := readAXMLUTF16Len(chunk[pos:])
			pos += n
			if pos+charLen*2 > len(chunk) {
				continue
			}
			u16 := make([]uint16, charLen)
			for j := 0; j < charLen; j++ {
				u16[j] = binary.LittleEndian.Uint16(chunk[pos+j*2 : pos+j*2+2])
			}
			out[i] = string(utf16.Decode(u16))
		}
	}
	return out, nil
}

func readAXMLUTF8Len(b []byte) (int, int) {
	if len(b) == 0 {
		return 0, 0
	}
	first := int(b[0])
	if first&0x80 == 0 {
		return first, 1
	}
	if len(b) < 2 {
		return 0, len(b)
	}
	return ((first & 0x7F) << 8) | int(b[1]), 2
}

func readAXMLUTF16Len(b []byte) (int, int) {
	if len(b) < 2 {
		return 0, len(b)
	}
	first := int(binary.LittleEndian.Uint16(b[0:2]))
	if first&0x8000 == 0 {
		return first, 2
	}
	if len(b) < 4 {
		return 0, len(b)
	}
	second := int(binary.LittleEndian.Uint16(b[2:4]))
	return ((first & 0x7FFF) << 16) | second, 4
}

func parseAXMLManifestStartElement(chunk []byte, headerSize int, pool []string, resMap []uint32) (apkManifestMeta, bool, error) {
	if headerSize+20 > len(chunk) {
		return apkManifestMeta{}, false, errors.New("start element too short")
	}
	ext := chunk[headerSize:]
	nameIdx := int(int32(binary.LittleEndian.Uint32(ext[4:8])))
	if nameIdx < 0 || nameIdx >= len(pool) || pool[nameIdx] != "manifest" {
		return apkManifestMeta{}, false, nil
	}

	attrStart := int(binary.LittleEndian.Uint16(ext[8:10]))
	attrSize := int(binary.LittleEndian.Uint16(ext[10:12]))
	attrCount := int(binary.LittleEndian.Uint16(ext[12:14]))
	if attrSize < 20 || attrStart < 0 || attrStart+attrCount*attrSize > len(ext) {
		return apkManifestMeta{}, false, errors.New("manifest attributes out of bounds")
	}

	var meta apkManifestMeta
	for i := 0; i < attrCount; i++ {
		a := ext[attrStart+i*attrSize : attrStart+(i+1)*attrSize]
		attrNameIdx := int(int32(binary.LittleEndian.Uint32(a[4:8])))
		rawValIdx := int(int32(binary.LittleEndian.Uint32(a[8:12])))
		valType := a[15]
		valData := binary.LittleEndian.Uint32(a[16:20])

		var attrName string
		if attrNameIdx >= 0 && attrNameIdx < len(pool) {
			attrName = pool[attrNameIdx]
		}
		var attrResID uint32
		if attrNameIdx >= 0 && attrNameIdx < len(resMap) {
			attrResID = resMap[attrNameIdx]
		}

		readStringVal := func() string {
			if valType == resTypeString && int(valData) >= 0 && int(valData) < len(pool) {
				return pool[valData]
			}
			if rawValIdx >= 0 && rawValIdx < len(pool) {
				return pool[rawValIdx]
			}
			if valType == resTypeIntDec || valType == resTypeIntHex {
				return strconv.FormatInt(int64(int32(valData)), 10)
			}
			return ""
		}

		switch {
		case attrResID == resAttrVersionCode || attrName == "versionCode":
			if valType == resTypeIntDec || valType == resTypeIntHex {
				meta.VersionCode = int(int32(valData))
			} else if s := readStringVal(); s != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
					meta.VersionCode = n
				}
			}
		case attrResID == resAttrVersionName || attrName == "versionName":
			meta.VersionName = strings.TrimSpace(readStringVal())
		case attrName == "package":
			meta.PackageName = strings.TrimSpace(readStringVal())
		case attrResID == resAttrVersionCodeMajor:
			// Standard MoodleMark versionCodes fit in 32 bits; ignore major unless needed.
		}
	}
	return meta, true, nil
}

// updatePolicyFileSchema allows optional JSON overrides in UPDATE_POLICY_FILE
// (using pointer fields so explicit 0 or "" can clear an env default).
type updatePolicyFileSchema struct {
	MinVersionCode *int    `json:"min_version_code"`
	ReleaseNotes   *string `json:"release_notes"`
	VersionCode    *int    `json:"version_code"`
	VersionName    *string `json:"version_name"`
}

type cachedUpdatePolicy struct {
	path    string
	size    int64
	modTime time.Time
	loaded  bool
	file    updatePolicyFileSchema
}

type effectiveUpdatePolicy struct {
	MinVersionCode int
	ReleaseNotes   string
	VersionCode    int // optional override (0 = use APK/config)
	VersionName    string
}

func (s *Server) resolveUpdatePolicyPath() string {
	if p := strings.TrimSpace(s.cfg.UpdatePolicyFile); p != "" {
		return p
	}
	if s.cfg.DBPath != "" {
		candidate := filepath.Join(filepath.Dir(s.cfg.DBPath), "update-policy.json")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func (s *Server) getEffectiveUpdatePolicy() effectiveUpdatePolicy {
	pol := effectiveUpdatePolicy{
		MinVersionCode: s.cfg.MinAndroidVersionCode,
		ReleaseNotes:   s.cfg.UpdateNotes,
	}
	p := s.resolveUpdatePolicyPath()
	if p == "" {
		return pol
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return pol
	}

	s.policyMu.Lock()
	cached := s.policyCache
	if cached.loaded && cached.path == p && cached.size == st.Size() && cached.modTime.Equal(st.ModTime()) {
		s.policyMu.Unlock()
		applyPolicyOverride(&pol, cached.file)
		return pol
	}
	s.policyMu.Unlock()

	raw, err := os.ReadFile(p)
	if err != nil {
		return pol
	}
	var parsed updatePolicyFileSchema
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return pol
	}

	s.policyMu.Lock()
	s.policyCache = cachedUpdatePolicy{
		path:    p,
		size:    st.Size(),
		modTime: st.ModTime(),
		loaded:  true,
		file:    parsed,
	}
	s.policyMu.Unlock()

	applyPolicyOverride(&pol, parsed)
	return pol
}

func applyPolicyOverride(dst *effectiveUpdatePolicy, src updatePolicyFileSchema) {
	if src.MinVersionCode != nil && *src.MinVersionCode >= 0 {
		dst.MinVersionCode = *src.MinVersionCode
	}
	if src.ReleaseNotes != nil {
		dst.ReleaseNotes = strings.TrimSpace(*src.ReleaseNotes)
	}
	if src.VersionCode != nil && *src.VersionCode > 0 {
		dst.VersionCode = *src.VersionCode
	}
	if src.VersionName != nil && strings.TrimSpace(*src.VersionName) != "" {
		dst.VersionName = strings.TrimSpace(*src.VersionName)
	}
}
