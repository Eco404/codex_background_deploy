package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ConfigFileMetadata is deliberately limited to ordinary configuration files.
// Executable entry points and directories must use their own ownership policy.
type ConfigFileMetadata struct {
	UID       uint32 `json:"uid"`
	GID       uint32 `json:"gid"`
	Mode      uint32 `json:"mode"`
	AccessACL string `json:"access_acl,omitempty"`
}

type configFileIdentity struct{ Device, Inode uint64 }
type configReplacement struct {
	ID, Target, Temporary, Source, Hash, PreviousHash, BackupID, TransactionID string
	Metadata                                                                   ConfigFileMetadata
	Identity                                                                   *configFileIdentity `json:",omitempty"`
}

func configFileMetadata(path string) (*ConfigFileMetadata, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("配置文件路径必须为规范绝对路径: %s", path)
	}
	if err := checkParents(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || st.Nlink != 1 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return nil, fmt.Errorf("配置文件必须是无特殊权限、无硬链接的普通文件: %s", path)
	}
	acl, err := configReadACL(path)
	if err != nil {
		return nil, err
	}
	return &ConfigFileMetadata{UID: st.Uid, GID: st.Gid, Mode: uint32(info.Mode().Perm()), AccessACL: acl}, nil
}
func configReadACL(path string) (string, error) {
	n, err := syscall.Getxattr(path, "system.posix_acl_access", nil)
	if errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("无法读取配置文件 ACL: %s: %w", path, err)
	}
	if n == 0 {
		return "", nil
	}
	if n > 65536 {
		return "", fmt.Errorf("配置文件 ACL 过大: %s", path)
	}
	data := make([]byte, n)
	n, err = syscall.Getxattr(path, "system.posix_acl_access", data)
	if err != nil {
		return "", fmt.Errorf("配置文件 ACL 在读取时变化: %s: %w", path, err)
	}
	return hex.EncodeToString(data[:n]), nil
}
func configSetACL(f *os.File, acl string) error {
	path := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	if acl == "" {
		err := syscall.Removexattr(path, "system.posix_acl_access")
		if errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP) {
			return nil
		}
		return err
	}
	data, err := hex.DecodeString(acl)
	if err != nil {
		return errors.New("记录的配置文件 ACL 无效")
	}
	return syscall.Setxattr(path, "system.posix_acl_access", data, 0)
}
func configCanOwn(meta ConfigFileMetadata) bool {
	if os.Geteuid() == 0 {
		return true
	}
	if meta.UID != uint32(os.Geteuid()) {
		return false
	}
	if meta.GID == uint32(os.Getegid()) {
		return true
	}
	groups, err := os.Getgroups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if uint32(g) == meta.GID {
			return true
		}
	}
	return false
}
func configDefaultMetadata(meta *ConfigFileMetadata) ConfigFileMetadata {
	if meta != nil {
		return *meta
	}
	return ConfigFileMetadata{UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Mode: 0600}
}

// Permission inspection never executes sudo and never creates directories.
func configPermissionRequirement(path string, meta *ConfigFileMetadata) (bool, error) {
	current, err := configFileMetadata(path)
	if err != nil {
		return false, err
	}
	if current != nil {
		f, err := os.Open(path)
		if err != nil {
			return false, fmt.Errorf("配置文件不可读，请先由所属用户授予读取权限（不会自动放宽权限）: %s: %w", path, err)
		}
		f.Close()
	}
	desired := configDefaultMetadata(meta)
	if desired.Mode&^uint32(0777) != 0 {
		return false, fmt.Errorf("配置文件不能使用特殊权限: %s", path)
	}
	parent := filepath.Dir(path)
	ancestor := parent
	for {
		info, err := os.Lstat(ancestor)
		if err == nil {
			if !info.IsDir() {
				return false, fmt.Errorf("配置文件父路径不是目录: %s", ancestor)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		next := filepath.Dir(ancestor)
		if next == ancestor {
			return false, err
		}
		ancestor = next
	}
	if err = syscall.Access(ancestor, 1); err != nil {
		return false, fmt.Errorf("配置目录不可遍历，请先修复目录访问权限: %s: %w", ancestor, err)
	}
	var fs syscall.Statfs_t
	if err = syscall.Statfs(ancestor, &fs); err != nil {
		return false, err
	}
	if fs.Flags&syscall.MS_RDONLY != 0 {
		return false, fmt.Errorf("配置文件位于只读文件系统，不能自动修复: %s", path)
	}
	writable := syscall.Access(ancestor, 2) == nil
	if ancestor != parent && !writable {
		return false, fmt.Errorf("配置目录尚不存在且上级目录不可写；请先创建所属用户可写的目录: %s", parent)
	}
	need := !configCanOwn(desired) || !writable
	// Sticky directories may prohibit replacing another user's file even when writable.
	if info, err := os.Stat(parent); err == nil && info.Mode()&os.ModeSticky != 0 && current != nil && os.Geteuid() != 0 {
		st := info.Sys().(*syscall.Stat_t)
		if current.UID != uint32(os.Geteuid()) && st.Uid != uint32(os.Geteuid()) {
			need = true
		}
	}
	return need, nil
}
func configPermissionNote(path string, meta *ConfigFileMetadata) (string, error) {
	need, err := configPermissionRequirement(path, meta)
	if err != nil {
		return "", err
	}
	if !need {
		return "", nil
	}
	m := configDefaultMetadata(meta)
	return fmt.Sprintf("%s：保留 uid=%d、gid=%d、权限 %04o；确认执行后需要 sudo -n，仅处理此配置文件的临时副本与原子替换", path, m.UID, m.GID, m.Mode), nil
}
func configSystemCommand(name string) (string, error) {
	for _, dir := range []string{"/usr/bin", "/bin"} {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("自动保留配置文件权限需要系统命令 %s", name)
}
func (a *App) configSudo(name string, args ...string) error {
	sudo, err := configSystemCommand("sudo")
	if err != nil {
		return err
	}
	command, err := configSystemCommand(name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err = a.Run(ctx, sudo, append([]string{"-n", "--", command}, args...)...)
	if err != nil {
		return fmt.Errorf("配置文件所需的 sudo -n %s 操作失败；请确认当前用户拥有相应 sudo 权限，无需以 root 运行整个部署器: %w", name, err)
	}
	return nil
}
func (a *App) preflightConfigPermissions(path string, meta *ConfigFileMetadata) error {
	need, err := configPermissionRequirement(path, meta)
	if err != nil {
		return err
	}
	if !need {
		return nil
	}
	if err = a.configSudo("true"); err != nil {
		return fmt.Errorf("无法自动保留 %s 的归属和权限: %w", path, err)
	}
	return nil
}

func configSnapshot(path, expectedHash string) (*ConfigFileMetadata, *syscall.Stat_t, error) {
	meta, err := configFileMetadata(path)
	if err != nil {
		return nil, nil, err
	}
	if meta == nil {
		if expectedHash != "" {
			return nil, nil, fmt.Errorf("配置文件已消失: %s", path)
		}
		return nil, nil, nil
	}
	if expectedHash == "" {
		return nil, nil, fmt.Errorf("配置文件已被其他程序创建: %s", path)
	}
	h, err := Hash(path)
	if err != nil {
		return nil, nil, err
	}
	if h != expectedHash {
		return nil, nil, fmt.Errorf("配置文件内容已变化，保留原件: %s", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	st := *info.Sys().(*syscall.Stat_t)
	return meta, &st, nil
}
func configRecheck(path, expectedHash string, meta *ConfigFileMetadata, st *syscall.Stat_t) error {
	next, ns, err := configSnapshot(path, expectedHash)
	if err != nil {
		return err
	}
	if (meta == nil) != (next == nil) || meta != nil && (*meta != *next || st.Dev != ns.Dev || st.Ino != ns.Ino || st.Ctim != ns.Ctim) {
		return fmt.Errorf("配置文件归属或身份已变化，保留原件: %s", path)
	}
	return nil
}
func (a *App) configReplacementAssociation(r *configReplacement) error {
	if r.BackupID != "" {
		b, err := a.ReadBackup(r.BackupID)
		if err != nil {
			return err
		}
		if b.Original != r.Target || (b.Hash != r.PreviousHash && b.Hash != r.Hash) {
			return errors.New("配置替换备份关联不匹配")
		}
		return a.VerifyBackup(b.ID)
	}
	path := a.transactionFile()
	if err := checkParents(path); err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("新配置文件缺少可验证事务: %w", err)
	}
	var tx Transaction
	if json.Unmarshal(raw, &tx) != nil || !validID(tx.ID) {
		return errors.New("配置替换事务记录无效")
	}
	if r.TransactionID != "" && r.TransactionID != tx.ID {
		return errors.New("配置替换事务已变化")
	}
	for _, resource := range tx.Resources {
		if resource.Path == r.Target && resource.Created && resource.Hash == r.Hash {
			r.TransactionID = tx.ID
			return nil
		}
	}
	return errors.New("新配置文件未登记到当前事务")
}
func (a *App) saveConfigReplacement(r configReplacement) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return AtomicWrite(filepath.Join(a.maintenanceRoot(), "transactions", "config-replacements", r.ID+".json"), raw, 0600)
}

// replaceConfigFile never chowns/chmods the original. The caller holds Lock,
// records a backup or created transaction resource, and has obtained approval.
func (a *App) replaceConfigFile(path string, data []byte, metadata *ConfigFileMetadata, expectedHash, backupID string) (result error) {
	before, identity, err := configSnapshot(path, expectedHash)
	if err != nil {
		return err
	}
	if err = a.preflightConfigPermissions(path, metadata); err != nil {
		return err
	}
	if err = a.EnsureData(); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	id := ID()
	r := configReplacement{ID: id, Target: path, Temporary: filepath.Join(filepath.Dir(path), ".codex-bg-config-"+id), Source: filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+id), Hash: HashBytes(data), PreviousHash: expectedHash, BackupID: backupID, Metadata: configDefaultMetadata(metadata)}
	if err = a.configReplacementAssociation(&r); err != nil {
		return err
	}
	if err = a.saveConfigReplacement(r); err != nil {
		return err
	}
	defer func() {
		if e := a.cleanupConfigReplacement(r); e != nil {
			result = errors.Join(result, e)
		}
	}()
	source, err := os.OpenFile(r.Source, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = configSetACL(source, ""); err != nil {
		source.Close()
		return err
	}
	if err = source.Chmod(0600); err != nil {
		source.Close()
		return err
	}
	if _, err = source.Write(data); err == nil {
		err = source.Sync()
	}
	closeErr := source.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	local, err := os.OpenFile(r.Temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		info, e := local.Stat()
		if e != nil {
			local.Close()
			return e
		}
		st := info.Sys().(*syscall.Stat_t)
		r.Identity = &configFileIdentity{Device: uint64(st.Dev), Inode: st.Ino}
		if e = a.saveConfigReplacement(r); e != nil {
			local.Close()
			return e
		}
		if e = configSetACL(local, ""); e != nil {
			local.Close()
			return e
		}
		if e = local.Chmod(0600); e != nil {
			local.Close()
			return e
		}
		if _, e = local.Write(data); e == nil {
			e = local.Sync()
		}
		ce := local.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
	} else if errors.Is(err, os.ErrPermission) {
		if err = checkParents(path); err != nil {
			return err
		}
		// install writes only an unpredictable, transaction-registered adjacent file.
		if _, err = os.Lstat(r.Temporary); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("临时配置路径已存在或不可检查: %s", r.Temporary)
		}
		if err = a.configSudo("install", "-m", "0600", "-o", strconv.Itoa(os.Geteuid()), "-g", strconv.Itoa(os.Getegid()), "--", r.Source, r.Temporary); err != nil {
			return err
		}
		info, e := os.Lstat(r.Temporary)
		if e != nil {
			return e
		}
		st := info.Sys().(*syscall.Stat_t)
		r.Identity = &configFileIdentity{Device: uint64(st.Dev), Inode: st.Ino}
		if err = a.saveConfigReplacement(r); err != nil {
			return err
		}
	} else {
		return err
	}
	if h, e := Hash(r.Temporary); e != nil || h != r.Hash {
		return errors.New("临时配置内容校验失败，原件未替换")
	}
	// Hold a non-following descriptor while setting mode, before giving ownership
	// away. A privileged chown uses -h, so even a swapped symlink cannot affect
	// the original file or another target.
	fd, err := syscall.Open(r.Temporary, syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	tempFile := os.NewFile(uintptr(fd), r.Temporary)
	info, err := tempFile.Stat()
	if err != nil {
		tempFile.Close()
		return err
	}
	tempStat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || tempStat.Nlink != 1 || uint64(tempStat.Dev) != r.Identity.Device || tempStat.Ino != r.Identity.Inode {
		tempFile.Close()
		return errors.New("临时配置文件身份已变化")
	}
	if err = configSetACL(tempFile, r.Metadata.AccessACL); err != nil {
		tempFile.Close()
		return fmt.Errorf("无法原样保留配置文件 ACL，原件未替换: %s: %w", path, err)
	}
	if err = tempFile.Chmod(os.FileMode(r.Metadata.Mode)); err != nil {
		tempFile.Close()
		return err
	}
	if err = tempFile.Chown(int(r.Metadata.UID), int(r.Metadata.GID)); err != nil {
		if !errors.Is(err, os.ErrPermission) {
			tempFile.Close()
			return err
		}
		if err = checkParents(r.Temporary); err == nil {
			err = a.configSudo("chown", "-h", "--", fmt.Sprintf("%d:%d", r.Metadata.UID, r.Metadata.GID), r.Temporary)
		}
		if err != nil {
			tempFile.Close()
			return err
		}
	}
	// Some container/NAS filesystems recalculate mode from ACL during chown.
	// Reapply it through the descriptor, never by following the target path.
	if err = tempFile.Chmod(os.FileMode(r.Metadata.Mode)); err != nil {
		if !errors.Is(err, os.ErrPermission) {
			tempFile.Close()
			return err
		}
		descriptor := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), tempFile.Fd())
		if err = a.configSudo("chmod", "--", fmt.Sprintf("%04o", r.Metadata.Mode), descriptor); err != nil {
			tempFile.Close()
			return err
		}
	}
	if err = tempFile.Sync(); err != nil {
		tempFile.Close()
		return err
	}
	if err = tempFile.Close(); err != nil {
		return err
	}
	got, err := configFileMetadata(r.Temporary)
	if err != nil {
		return err
	}
	if got == nil || *got != r.Metadata {
		return errors.New("临时配置文件归属或权限校验失败")
	}
	if err = configRecheck(path, expectedHash, before, identity); err != nil {
		return err
	}
	if err = verifyConfigTemporary(r); err != nil {
		return err
	}
	if err = os.Rename(r.Temporary, path); err != nil {
		if !errors.Is(err, os.ErrPermission) {
			return err
		}
		if err = configRecheck(path, expectedHash, before, identity); err != nil {
			return err
		}
		if err = a.configSudo("mv", "-fT", "--", r.Temporary, path); err != nil {
			return err
		}
	}
	got, err = configFileMetadata(path)
	if err != nil {
		return err
	}
	h, err := Hash(path)
	if err != nil {
		return err
	}
	if got == nil || *got != r.Metadata || h != r.Hash {
		return errors.New("替换后配置校验失败；请保留事务并执行恢复")
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		defer d.Close()
		if err = d.Sync(); err != nil {
			return err
		}
	}
	return nil
}

func verifyConfigTemporary(r configReplacement) error {
	if err := checkParents(r.Temporary); err != nil {
		return err
	}
	meta, err := configFileMetadata(r.Temporary)
	if err != nil {
		return err
	}
	if meta == nil || *meta != r.Metadata {
		return errors.New("临时配置文件归属或权限已变化")
	}
	info, err := os.Lstat(r.Temporary)
	if err != nil {
		return err
	}
	st := info.Sys().(*syscall.Stat_t)
	if r.Identity == nil || uint64(st.Dev) != r.Identity.Device || st.Ino != r.Identity.Inode {
		return errors.New("临时配置文件已被替换")
	}
	hash, err := Hash(r.Temporary)
	if err != nil {
		return err
	}
	if hash != r.Hash {
		return errors.New("临时配置内容已变化")
	}
	return nil
}

func (a *App) removeConfigFile(path, expectedHash string, metadata *ConfigFileMetadata) error {
	before, st, err := configSnapshot(path, expectedHash)
	if err != nil {
		return err
	}
	if before == nil {
		return nil
	}
	if metadata != nil && *metadata != *before {
		return fmt.Errorf("配置文件归属或权限已变化，保留文件: %s", path)
	}
	if err = a.preflightConfigPermissions(path, before); err != nil {
		return err
	}
	if err = configRecheck(path, expectedHash, before, st); err != nil {
		return err
	}
	if err = os.Remove(path); err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrPermission) {
		return err
	}
	if err = configRecheck(path, expectedHash, before, st); err != nil {
		return err
	}
	return a.configSudo("rm", "--", path)
}

func (a *App) cleanupConfigReplacement(r configReplacement) error {
	if err := a.configReplacementAssociation(&r); err != nil {
		return err
	}
	for _, path := range []string{r.Temporary, r.Source} {
		if err := checkParents(path); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || st.Nlink != 1 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return fmt.Errorf("临时配置文件身份异常，保留: %s", path)
		}
		if path == r.Source {
			if st.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
				return fmt.Errorf("配置来源临时文件归属变化，保留: %s", path)
			}
		} else {
			if r.Identity != nil {
				if uint64(st.Dev) != r.Identity.Device || st.Ino != r.Identity.Inode {
					return fmt.Errorf("临时配置文件已被替换，保留: %s", path)
				}
			} else {
				// A crash can precede persisting the newly created inode. At
				// this stage both local creation and sudo install create only
				// a private file owned by this user. The verified backup or
				// active transaction plus exact random name authorizes cleanup
				// of empty/partial content; a completed hash is not required.
				if st.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
					return fmt.Errorf("中断的临时配置文件归属或权限无法验证，保留: %s", path)
				}
			}
			if st.Uid != uint32(os.Geteuid()) && st.Uid != r.Metadata.UID {
				return fmt.Errorf("临时配置文件归属变化，保留: %s", path)
			}
		}
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			if path == r.Source || !errors.Is(err, os.ErrPermission) {
				return err
			}
			if err = a.configSudo("rm", "--", path); err != nil {
				return err
			}
		}
	}
	return os.Remove(filepath.Join(a.maintenanceRoot(), "transactions", "config-replacements", r.ID+".json"))
}
func (a *App) cleanupConfigReplacements() error {
	dir := filepath.Join(a.maintenanceRoot(), "transactions", "config-replacements")
	if err := checkParents(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record := filepath.Join(dir, entry.Name())
		if err = checkParents(record); err != nil {
			return err
		}
		info, e := os.Lstat(record)
		if e != nil {
			return e
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return fmt.Errorf("配置替换恢复记录不是可信普通文件: %s", record)
		}
		raw, e := os.ReadFile(record)
		if e != nil {
			return e
		}
		var r configReplacement
		if json.Unmarshal(raw, &r) != nil {
			return errors.New("配置文件替换恢复记录无效")
		}
		if !validID(r.ID) || entry.Name() != r.ID+".json" || !filepath.IsAbs(r.Target) || filepath.Clean(r.Target) != r.Target || r.Temporary != filepath.Join(filepath.Dir(r.Target), ".codex-bg-config-"+r.ID) || r.Source != filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+r.ID) {
			return errors.New("配置文件替换恢复路径无效")
		}
		if err = a.cleanupConfigReplacement(r); err != nil {
			return err
		}
	}
	return nil
}
