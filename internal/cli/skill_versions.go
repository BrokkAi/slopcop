package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
)

// skillStampName is the file in the skill folder that records which version
// wrote the skill and what each file held, so the next update can name the
// version it replaces and tell local edits from it.
const skillStampName = ".slopcop-skill.json"

// skillVersionUnknown is the version of a skill that matches no release.
const skillVersionUnknown = "unknown"

// releaseNotesURL, followed by a release tag, is that release's notes.
const releaseNotesURL = "https://github.com/BrokkAi/slopcop/releases/tag/"

// releaseTag matches the version of a released build, vX.Y.Z. A pre-release
// (v1.2.3-rc.1) and a development build ("dev", v1.2.3-4-gabc1234) do not
// match.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// releasedSkillFiles are the skill files the releases before the stamp
// installed, by path and SHA-256, each with the newest release that shipped
// it. A skill from those releases has no stamp, so this is how an update
// tells one from a skill with local edits. Later releases write a stamp, so
// this list never grows.
var releasedSkillFiles = map[string]map[string]string{
	"SKILL.md": {
		"b81c9461e0bee46ce2a5739643d02d795259a5e61bec70df5974717d6046a86e": "v0.0.3",
		"d1700486a79987c6b086d7689edecf7ce437386a483b59180649544c31f64a6c": "v0.0.4",
		"b65fbd8c6b9568354905687c8582ac9feb01269f5d3897183cb006f8df161940": "v0.0.5",
		"3fd0cd788bbfc15c0a45b71de37d3775f586b4694e598f39a5502684490656fe": "v0.0.6",
		"a9d45700a229313ed50a91c88fe7cf52990a91628e4bd8fb198cb120ae90a927": "v0.0.7",
		"a7baf7f5be828b734a0b1d0d3b8eb04f9f941087931af4581c4bcf72f063e5a4": "v0.0.8",
		"506acaa83b67693f56aff616f32d0224091d5602462e1b330166ade1840bd7f8": "v0.0.9",
		"8c43eef3165cdd517e4c6a0e8ce97f17a6cdf68332834fd51db79d854b7cc25d": "v0.0.10",
	},
	"agents/openai.yaml": {
		"2b3ebe4e9299ac6c1eed486258fb9789338fb904622773a462ec3f227c180765": "v0.0.10",
	},
}

// skillStamp is the content of the stamp file. Files maps each skill file,
// by slash-separated path, to the SHA-256 it was written with.
type skillStamp struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// skillRecordName is the file in a skills directory, next to the skill
// folders, that records which bundled skills the directory has been offered.
// It is what tells a skill that is new in a release, which the sync installs,
// from one the user removed, which stays removed.
//
// It is not in the skills' stamps because an older slopcop on the same
// machine, such as one a project pins, rewrites those when it syncs and would
// drop the record. No release from before the record touches this file.
const skillRecordName = ".slopcop-skills.json"

// skillRecord is the content of the record file. Offered names, sorted, each
// bundled skill that `slopcop init` or a release's sync installed in the
// directory or found there.
type skillRecord struct {
	Offered []string `json:"offered"`
}

// skillsBeforeRecord are the bundled skills of the releases that kept no
// record. Every one of them whose `slopcop init` wrote user-level skills
// (v0.0.18 on) installed exactly these two, so a skills directory with
// skills and no record has been offered both, and a later skill is new to
// it. This list never grows: a release that adds a skill records it.
var skillsBeforeRecord = []string{skillName, auditSkillName}

// readSkillRecord reads the skills directory's record, and reports whether
// there is one. A record that is there but cannot be read is an error, not a
// directory without one: read as that, the skills the user removed would come
// back.
func readSkillRecord(skillsDir string) ([]string, bool, error) {
	path := filepath.Join(skillsDir, skillRecordName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	var record skillRecord
	if err == nil {
		err = json.Unmarshal(data, &record)
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return record.Offered, true, nil
}

// writeSkillRecord records offered as what skillsDir has been offered.
func writeSkillRecord(skillsDir string, offered []string) error {
	data, err := json.MarshalIndent(skillRecord{Offered: offered}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the skill record: %w", err)
	}
	path := filepath.Join(skillsDir, skillRecordName)
	if err := writeFileWhole(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// installedSkills is what one skills directory holds of the bundle.
type installedSkills struct {
	// present has the bundled skills that are in the directory.
	present map[string]bool
	// offered has the skills the directory has been offered: its record's,
	// or without one those of the releases that kept none.
	offered map[string]bool
	// recorded is the record as the directory has it, nil without one.
	recorded []string
}

// readInstalledSkills reports which bundled skills skillsDir holds and which
// it has been offered.
func readInstalledSkills(skillsDir string) (installedSkills, error) {
	state := installedSkills{present: map[string]bool{}, offered: map[string]bool{}}
	for _, name := range bundledSkillNames {
		dir := filepath.Join(skillsDir, name)
		if _, err := os.Stat(filepath.Join(dir, skillFileName)); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return state, fmt.Errorf("stat %s: %w", dir, err)
		}
		state.present[name] = true
	}
	offered, recorded, err := readSkillRecord(skillsDir)
	if err != nil {
		return state, err
	}
	if recorded {
		state.recorded = offered
	} else {
		offered = skillsBeforeRecord
	}
	for _, name := range offered {
		state.offered[name] = true
	}
	return state, nil
}

// sortedNames returns the names in set, sorted.
func sortedNames(set map[string]bool) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func fileDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writeSkillStamp records files as what version wrote into dir.
func writeSkillStamp(dir, version string, files []skillFile) error {
	stamp := skillStamp{Version: version, Files: map[string]string{}}
	for _, file := range files {
		stamp.Files[filepath.ToSlash(file.relative)] = fileDigest(file.data)
	}
	return saveSkillStamp(dir, stamp)
}

// saveSkillStamp writes the stamp file whole: under a temporary name, then
// moved into place. Checks run side by side, and one that read a stamp cut
// short by another's write would take the skill for one with local edits.
func saveSkillStamp(dir string, stamp skillStamp) error {
	data, err := json.MarshalIndent(stamp, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the skill stamp: %w", err)
	}
	// A move that is refused, as it can be on Windows while another process
	// has the stamp open, is an error and not a reason to write in place,
	// which is the write that can be read cut short. The next run writes it.
	path := filepath.Join(dir, skillStampName)
	if err := writeFileWhole(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// skillStampTemp is the name prefix of a stamp being written. readSkillDir
// leaves such files out, so one a killed run left behind is not taken for a
// local edit.
const skillStampTemp = skillStampName + "."

// writeFileWhole writes data beside path and renames it over path.
func writeFileWhole(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(temp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// readSkillStamp reads the stamp in dir. A missing or unreadable stamp is
// reported as none.
func readSkillStamp(dir string) (skillStamp, bool) {
	var stamp skillStamp
	data, err := os.ReadFile(filepath.Join(dir, skillStampName))
	if err != nil || json.Unmarshal(data, &stamp) != nil || stamp.Files == nil {
		return skillStamp{}, false
	}
	return stamp, true
}

// readSkillDir returns every file in dir but the stamp, by slash-separated
// path, with its SHA-256. A missing dir holds no files.
func readSkillDir(dir string) (map[string]string, error) {
	present := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if relative == skillStampName || strings.HasPrefix(relative, skillStampTemp) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		present[filepath.ToSlash(relative)] = fileDigest(data)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	return present, nil
}

// changedSkillFiles names, sorted, the files the bundle adds, rewrites or no
// longer has, compared with what is present.
func changedSkillFiles(present map[string]string, files []skillFile) []string {
	bundled := map[string]bool{}
	var changed []string
	for _, file := range files {
		path := filepath.ToSlash(file.relative)
		bundled[path] = true
		if present[path] != fileDigest(file.data) {
			changed = append(changed, path)
		}
	}
	for path := range present {
		if !bundled[path] {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// skillOrigin names the version of the skill present and reports whether it
// has local edits: a file its stamp, or without one any release, did not
// write. Without a stamp, the version is the release whose SKILL.md is there.
func skillOrigin(present map[string]string, stamp skillStamp, stamped bool) (string, bool) {
	edited := false
	for path, digest := range present {
		if stamped {
			edited = edited || stamp.Files[path] != digest
		} else if _, released := releasedSkillFiles[path][digest]; !released {
			edited = true
		}
	}
	from := stamp.Version
	if !stamped {
		from = releasedSkillFiles[skillFileName][present[skillFileName]]
	}
	if from == "" {
		from = skillVersionUnknown
	}
	return from, edited
}

// backupSkill copies the files present in dir into a new folder under the
// skill backup directory, named for the harness and the time, and returns
// that folder.
func backupSkill(dir string, present map[string]string) (string, error) {
	root, err := config.SkillBackupDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", root, err)
	}
	// dir is <harness home>/skills/slopcop.
	harness := strings.TrimPrefix(filepath.Base(filepath.Dir(filepath.Dir(dir))), ".")
	name := harness + "-" + time.Now().UTC().Format("20060102T150405Z")
	backup := filepath.Join(root, name)
	for attempt := 2; ; attempt++ {
		err := os.Mkdir(backup, 0o755)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("create %s: %w", backup, err)
		}
		backup = filepath.Join(root, name+"-"+strconv.Itoa(attempt))
	}
	for path := range present {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		target := filepath.Join(backup, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", fmt.Errorf("create %s: %w", filepath.Dir(target), err)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return "", fmt.Errorf("write %s: %w", target, err)
		}
	}
	return backup, nil
}

// removeUnbundled deletes the files present in dir that the bundle does not
// have, and the folders that leaves empty.
func removeUnbundled(dir string, present map[string]string, files []skillFile) error {
	bundled := map[string]bool{}
	for _, file := range files {
		bundled[filepath.ToSlash(file.relative)] = true
	}
	for path := range present {
		if bundled[path] {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", full, err)
		}
		// A folder that still holds something fails to go, and stays.
		for parent := filepath.Dir(full); parent != dir; parent = filepath.Dir(parent) {
			if os.Remove(parent) != nil {
				break
			}
		}
	}
	return nil
}
