package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

var noSuchVolume = regexp.MustCompile(`(?i)\bno such volume\b`)

// DockerVolumeExists ports docker_volume_exists. Only a CommandError whose
// output says "no such volume" means false; any other failure is returned.
func DockerVolumeExists(name string) (bool, error) {
	_, err := run([]string{"docker", "volume", "inspect", name}, runner.Options{Capture: true})
	if err == nil {
		return true, nil
	}
	if ce, ok := runner.AsCommandError(err); ok && noSuchVolume.MatchString(ce.Stdout+"\n"+ce.Stderr) {
		return false, nil
	}
	return false, err
}

// ValidateDockerEnvironment ports validate_docker_environment: no
// DOCKER_HOST/DOCKER_CONTEXT override, a local rootful Unix socket, and no
// rootless daemon. It returns the endpoint.
func ValidateDockerEnvironment() (string, error) {
	var overrides []string
	for _, name := range []string{"DOCKER_HOST", "DOCKER_CONTEXT"} {
		if os.Getenv(name) != "" {
			overrides = append(overrides, name)
		}
	}
	if len(overrides) > 0 {
		return "", errs.Runtime("Docker endpoint overrides are not supported: %s", strings.Join(overrides, ", "))
	}
	result, err := run([]string{"docker", "context", "inspect", "--format", "{{json .Endpoints.docker.Host}}"},
		runner.Options{Capture: true})
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(result.Stdout)
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return "", errs.Runtime("cannot determine Docker daemon endpoint")
	}
	endpoint, ok := decoded.(string)
	if !ok || !strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "unix:///run/user/") {
		return "", errs.Runtime("only a local rootful Docker Unix socket is supported: %v", decoded)
	}
	result, err = run([]string{"docker", "info", "--format", "{{json .SecurityOptions}}"}, runner.Options{Capture: true})
	if err != nil {
		return "", err
	}
	if strings.Contains(strings.ToLower(result.Stdout), "rootless") {
		return "", errs.Runtime("rootless Docker is not supported")
	}
	return endpoint, nil
}

// HelperDockerfileEnv names the release-bundled helper Dockerfile.
const HelperDockerfileEnv = "HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_DOCKERFILE"

// VolumeHelperDockerfile ports volume_helper_dockerfile: the absolute path
// of an existing regular file named by HelperDockerfileEnv, or "".
func VolumeHelperDockerfile() string {
	value := os.Getenv(HelperDockerfileEnv)
	if value == "" || !filepath.IsAbs(value) {
		return ""
	}
	if info, err := os.Stat(value); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return value
}

// VolumeHelperImagePresent ports volume_helper_image_present. A failing
// inspect is false; a docker that cannot be started is an error.
func VolumeHelperImagePresent(c types.GlobalConfig) (bool, error) {
	_, err := run([]string{"docker", "image", "inspect", str(c["volume_helper_image"])}, runner.Options{Capture: true})
	if _, ok := runner.AsCommandError(err); ok {
		return false, nil
	}
	return err == nil, err
}

// EnsureVolumeHelperImage ports ensure_volume_helper_image: rebuild the
// rsync helper image from the bundled Dockerfile when it is missing.
func EnsureVolumeHelperImage(c types.GlobalConfig) (string, error) {
	image := str(c["volume_helper_image"])
	present, err := VolumeHelperImagePresent(c)
	if err != nil || present {
		return image, err
	}
	dockerfile := VolumeHelperDockerfile()
	if dockerfile == "" {
		return "", errs.Runtime("Docker helper image is missing: %s; rebuild it with "+
			"`docker build -t %s -f Dockerfile.volume-rsync .` "+
			"from the homelab-backup source or rerun install.sh", image, image)
	}
	fmt.Fprintf(stdio.Err, "WARNING: Docker helper image %s is missing; rebuilding it from %s\n", image, dockerfile)
	ctx, err := os.MkdirTemp("", "homelab-backup-helper-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(ctx)
	if _, err := run([]string{"docker", "build", "--tag", image, "--file", dockerfile, ctx}, runner.Options{}); err != nil {
		return "", err
	}
	return image, nil
}

// DockerVolumeDetails ports docker_volume_details: the single object of
// "docker volume inspect".
func DockerVolumeDetails(name string) (map[string]any, error) {
	result, err := run([]string{"docker", "volume", "inspect", name}, runner.Options{Capture: true})
	if err != nil {
		return nil, err
	}
	var values []map[string]any
	if err := json.Unmarshal([]byte(result.Stdout), &values); err != nil {
		return nil, errs.Errorf(errs.JSONDecodeError, "invalid Docker volume inspection JSON: %v", err)
	}
	if len(values) != 1 {
		return nil, errs.Runtime("unexpected Docker volume inspection result: %s", name)
	}
	return values[0], nil
}

func labelsOf(details map[string]any) map[string]any {
	labels, _ := details["Labels"].(map[string]any)
	return labels
}

// ValidateVolumeIdentity ports validate_volume_identity: with a logical
// name, the volume's Compose labels must name projectName and logicalName.
func ValidateVolumeIdentity(name, projectName, logicalName string) (map[string]any, error) {
	details, err := DockerVolumeDetails(name)
	if err != nil {
		return nil, err
	}
	labels := labelsOf(details)
	if logicalName != "" && (labels["com.docker.compose.project"] != projectName ||
		labels["com.docker.compose.volume"] != logicalName) {
		return nil, errs.Runtime("Docker volume labels do not match Compose identity: %s", name)
	}
	return details, nil
}

// VolumeOwnedByOperation ports volume_owned_by_operation.
func VolumeOwnedByOperation(name, operationID string) (bool, error) {
	details, err := DockerVolumeDetails(name)
	if err != nil {
		return false, err
	}
	return labelsOf(details)["io.homelab-backup.operation"] == operationID, nil
}

// RestoreVolumeOptions are create_restore_volume's keyword arguments.
// Driver, DriverOpts and Labels are raw Compose model values; nil is
// Python's None, which also decides whether the result is inspected.
type RestoreVolumeOptions struct {
	ProjectName string
	OperationID string
	Driver      any
	DriverOpts  any
	Labels      any
	// OnCreated runs right after "docker volume create" succeeded.
	OnCreated func(name string)
}

type labelPair struct{ key, value string }

// stringMapping is create_restore_volume.string_mapping, with keys
// sorted (Compose emits its maps sorted, so this is the document order).
func stringMapping(value any, field string, nullAsEmpty bool) ([]labelPair, error) {
	if value == nil {
		return nil, nil
	}
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, errs.Value("%s must be a mapping", field)
	}
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		if key == "" {
			return nil, errs.Value("%s keys must be non-empty strings", field)
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := make([]labelPair, 0, len(keys))
	for _, key := range keys {
		item := mapping[key]
		if item == nil && nullAsEmpty {
			item = ""
		}
		s, ok := item.(string)
		if !ok {
			return nil, errs.Value("%s values must be strings", field)
		}
		out = append(out, labelPair{key, s})
	}
	return out, nil
}

// update is dict.update on an ordered mapping: existing keys keep their
// position.
func update(pairs []labelPair, key, value string) []labelPair {
	for i := range pairs {
		if pairs[i].key == key {
			pairs[i].value = value
			return pairs
		}
	}
	return append(pairs, labelPair{key, value})
}

// CreateRestoreVolume ports create_restore_volume: create a labelled
// Docker volume for a restore and verify what Docker created.
func CreateRestoreVolume(name, service string, source map[string]any, opts RestoreVolumeOptions) error {
	name, err := manifest.ValidateDockerVolumeName(name, "")
	if err != nil {
		return err
	}
	driver := ""
	if opts.Driver != nil {
		s, ok := opts.Driver.(string)
		if !ok || s == "" {
			return errs.Value("Docker volume driver must be a non-empty string")
		}
		driver = s
	}
	options, err := stringMapping(opts.DriverOpts, "Docker volume driver options", false)
	if err != nil {
		return err
	}
	labels, err := stringMapping(opts.Labels, "Docker volume labels", true)
	if err != nil {
		return err
	}
	labels = update(labels, "io.homelab-backup.service", service)
	labels = update(labels, "io.homelab-backup.source", str(source["id"]))
	if opts.OperationID != "" {
		labels = update(labels, "io.homelab-backup.operation", opts.OperationID)
	}
	composeVolume := str(source["compose_volume"])
	if truthy(source["compose_volume"]) {
		if opts.ProjectName == "" {
			return errs.Value("Compose-managed restore volume requires a project name")
		}
		labels = update(labels, "com.docker.compose.project", opts.ProjectName)
		labels = update(labels, "com.docker.compose.volume", composeVolume)
	}
	command := []string{"docker", "volume", "create"}
	if opts.Driver != nil {
		command = append(command, "--driver", driver)
	}
	for _, o := range options {
		command = append(command, "--opt", o.key+"="+o.value)
	}
	for _, l := range labels {
		command = append(command, "--label", l.key+"="+l.value)
	}
	command = append(command, name)
	result, err := run(command, runner.Options{Capture: true})
	if err != nil {
		return err
	}
	if opts.OnCreated != nil {
		opts.OnCreated(name)
	}
	if created := strings.TrimSpace(result.Stdout); created != name {
		owned := true
		if opts.OperationID != "" {
			if owned, err = VolumeOwnedByOperation(name, opts.OperationID); err != nil {
				return err
			}
		}
		if owned {
			if _, err := run([]string{"docker", "volume", "rm", name}, runner.Options{}); err != nil {
				return err
			}
		}
		return errs.Runtime("Docker created an unexpected volume: %s", created)
	}
	if opts.OperationID == "" && opts.Driver == nil && opts.DriverOpts == nil && opts.Labels == nil &&
		!truthy(source["compose_volume"]) {
		return nil
	}
	details, err := DockerVolumeDetails(name)
	if err != nil {
		return err
	}
	if n, ok := details["Name"]; ok && n != nil && n != name {
		return errs.Runtime("Docker volume name does not match restore target: %s", name)
	}
	if opts.Driver != nil && details["Driver"] != driver {
		return errs.Runtime("Docker volume driver does not match Compose model: %s", name)
	}
	if opts.DriverOpts != nil {
		actual, _ := details["Options"].(map[string]any)
		same := len(actual) == len(options)
		for _, o := range options {
			same = same && actual[o.key] == o.value
		}
		if !same {
			return errs.Runtime("Docker volume options do not match Compose model: %s", name)
		}
	}
	actual := labelsOf(details)
	var mismatched []string
	for _, l := range labels {
		if actual[l.key] != l.value {
			mismatched = append(mismatched, l.key)
		}
	}
	if len(mismatched) > 0 {
		slices.Sort(mismatched)
		return errs.Runtime("Docker volume labels do not match restore specification: %s: %s",
			name, strings.Join(mismatched, ", "))
	}
	return nil
}

// MountConflictOptions are docker_mount_conflicts' keyword arguments; the
// zero value is Python's default (running containers, writable mounts).
type MountConflictOptions struct {
	IncludeStopped  bool
	IncludeReadOnly bool // writable_only=False
}

// DockerMountConflicts ports docker_mount_conflicts: the containers that
// mount one of targetPaths or volumeNames. The docker commands are echoed
// and their exit status is checked by security.DockerMountUsers.
func DockerMountConflicts(targetPaths, volumeNames []string, opts MountConflictOptions) ([]string, error) {
	return security.DockerMountUsers(targetPaths, volumeNames, security.DockerMountUsersOptions{
		IncludeStopped:  opts.IncludeStopped,
		IncludeReadOnly: opts.IncludeReadOnly,
		Run: func(argv []string, _ runner.Options) (runner.Result, error) {
			return run(argv, runner.Options{Capture: true, NoCheck: true})
		},
	})
}

// DockerProjectContainers ports docker_project_containers: the IDs of the
// Compose project's (running, or with includeStopped all) containers.
func DockerProjectContainers(projectName string, includeStopped bool) ([]string, error) {
	command := []string{"docker", "ps"}
	if includeStopped {
		command = append(command, "-a")
	}
	command = append(command, "-q", "--filter", "label=com.docker.compose.project="+projectName)
	result, err := run(command, runner.Options{Capture: true})
	if err != nil {
		return nil, err
	}
	return strings.Fields(result.Stdout), nil
}

// ResolvedVolume is one (source, actual Docker volume name) pair of
// resolved_volume_sources.
type ResolvedVolume struct {
	Source map[string]any
	Name   string
}

// ResolvedVolumeSources ports resolved_volume_sources. model nil asks
// Compose for each compose_volume source, as Python's model=None does.
func ResolvedVolumeSources(m types.ServiceManifest, model map[string]any) ([]ResolvedVolume, error) {
	var resolved []ResolvedVolume
	seen := map[string]string{}
	for _, source := range sources(m, "volumes") {
		name, err := manifest.ActualVolumeName(m, source, model)
		if err != nil {
			return nil, err
		}
		id := str(source["id"])
		if previous, ok := seen[name]; ok {
			return nil, errs.Value("duplicate Docker volume target %s for sources %s and %s",
				errs.PyRepr(name), errs.PyRepr(previous), errs.PyRepr(id))
		}
		seen[name] = id
		resolved = append(resolved, ResolvedVolume{Source: source, Name: name})
	}
	return resolved, nil
}

func pathTargets(m types.ServiceManifest) []string {
	var targets []string
	for _, source := range sources(m, "paths") {
		targets = append(targets, manifest.SourcePath(m, source))
	}
	return targets
}

// ValidateNoDockerWriters ports validate_no_docker_writers: refuse while
// the project still runs (if it must be stopped) or while a container
// mounts a path or volume source writable. projectName is the Compose
// identity's project_name.
func ValidateNoDockerWriters(m types.ServiceManifest, projectName string, resolved []ResolvedVolume, projectMustBeStopped bool) error {
	if projectMustBeStopped {
		running, err := DockerProjectContainers(projectName, false)
		if err != nil {
			return err
		}
		if len(running) > 0 {
			return errs.Runtime("Compose project still has running containers: %s", strings.Join(running, ", "))
		}
	}
	names := make([]string, len(resolved))
	for i, r := range resolved {
		names[i] = r.Name
	}
	conflicts, err := DockerMountConflicts(pathTargets(m), names, MountConflictOptions{})
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return errs.Runtime("backup sources are still mounted by containers: %s", strings.Join(conflicts, ", "))
	}
	return nil
}

// DockerWriterMaps ports docker_writer_maps: per path source and per
// volume source, the containers that mount it writable. Sources without
// writers are absent.
func DockerWriterMaps(m types.ServiceManifest, resolved []ResolvedVolume) (paths, volumes map[string][]string, err error) {
	paths, volumes = map[string][]string{}, map[string][]string{}
	for _, source := range sources(m, "paths") {
		conflicts, err := DockerMountConflicts([]string{manifest.SourcePath(m, source)}, nil, MountConflictOptions{})
		if err != nil {
			return nil, nil, err
		}
		if len(conflicts) > 0 {
			paths[str(source["id"])] = conflicts
		}
	}
	for _, r := range resolved {
		conflicts, err := DockerMountConflicts(nil, []string{r.Name}, MountConflictOptions{})
		if err != nil {
			return nil, nil, err
		}
		if len(conflicts) > 0 {
			volumes[str(r.Source["id"])] = conflicts
		}
	}
	return paths, volumes, nil
}

// ComposeVolumeIdentity is one volume of ComposeIdentity, shaped like
// inventory.ComposeVolumeIdentityModel.
type ComposeVolumeIdentity struct {
	ID          string  `json:"id"`
	LogicalName *string `json:"logical_name"`
	ActualName  string  `json:"actual_name"`
}

// ComposeIdentity is compose_identity's mapping, shaped like
// inventory.ComposeIdentityModel.
type ComposeIdentity struct {
	ProjectName  string                  `json:"project_name"`
	Services     []string                `json:"services"`
	ComposeFiles []string                `json:"compose_files"`
	Volumes      []ComposeVolumeIdentity `json:"volumes"`
}

// ComposeIdentityOf ports compose_identity for an already loaded Compose
// model and resolved volumes (every production caller has both).
func ComposeIdentityOf(m types.ServiceManifest, model map[string]any, resolved []ResolvedVolume) ComposeIdentity {
	project := str(model["name"])
	if !truthy(model["name"]) {
		project = filepath.Base(str(m["_dir"]))
	}
	services, _ := model["services"].(map[string]any)
	identity := ComposeIdentity{
		ProjectName:  project,
		Services:     make([]string, 0, len(services)),
		ComposeFiles: []string{"compose.yaml"},
		Volumes:      make([]ComposeVolumeIdentity, 0, len(resolved)),
	}
	for name := range services {
		identity.Services = append(identity.Services, name)
	}
	slices.Sort(identity.Services)
	if compose, ok := m["compose"].(map[string]any); ok {
		if _, ok := compose["files"]; ok {
			identity.ComposeFiles = stringList(compose, "files")
		}
	}
	for _, r := range resolved {
		identity.Volumes = append(identity.Volumes, ComposeVolumeIdentity{
			ID: str(r.Source["id"]), LogicalName: optString(r.Source, "compose_volume"), ActualName: r.Name,
		})
	}
	return identity
}

// Hooks ports hooks: run each consistency.<key> hook with bash in the
// service directory.
func Hooks(m types.ServiceManifest, key string) error {
	consistency, _ := m["consistency"].(map[string]any)
	for _, hook := range stringList(consistency, key) {
		if _, err := run([]string{"/bin/bash", "-euo", "pipefail", "-c", hook}, runner.Options{Dir: str(m["_dir"])}); err != nil {
			return err
		}
	}
	return nil
}

// RunningServices ports running_services: the Compose services that are
// running now.
func RunningServices(m types.ServiceManifest) ([]string, error) {
	result, err := manifest.ComposeRun(m, []string{"ps", "--services", "--filter", "status=running"},
		runner.Options{Capture: true}, run)
	if err != nil {
		return nil, err
	}
	var services []string
	for _, line := range strings.Split(result.Stdout, "\n") {
		if strings.TrimSpace(line) != "" {
			services = append(services, line)
		}
	}
	return services, nil
}
