package runtime

import (
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const defaultWorkerPATH = "/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// ToolchainVolume describes a read-only OCI ImageVolume (KEP-4639) mounted at /opt/tc/<name>.
type ToolchainVolume struct {
	Name       string `json:"name"`
	Reference  string `json:"reference"`
	PullPolicy string `json:"pull_policy,omitempty"`
}

// ParseImageVolumes parses either a JSON array of ToolchainVolume specs
// (e.g. `[{"name":"go","reference":"ghcr.io/org/tc-go:1.24"}]`) or a comma-separated
// `name=ref,name2=ref2` string, sanitizing volume names to valid RFC 1123 DNS labels.
func ParseImageVolumes(raw string) []ToolchainVolume {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}

	var parsed []ToolchainVolume
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil
		}
	} else {
		for _, item := range strings.Split(trimmed, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			name, ref, ok := strings.Cut(item, "=")
			if !ok {
				continue
			}
			parsed = append(parsed, ToolchainVolume{
				Name:      strings.TrimSpace(name),
				Reference: strings.TrimSpace(ref),
			})
		}
	}

	out := make([]ToolchainVolume, 0, len(parsed))
	seen := make(map[string]struct{}, len(parsed))
	for _, tc := range parsed {
		ref := strings.TrimSpace(tc.Reference)
		if ref == "" {
			continue
		}
		safeName := sanitizeToolchainName(tc.Name)
		if safeName == "" {
			safeName = deriveToolchainName(ref)
		}
		if safeName == "" {
			continue
		}
		if _, dup := seen[safeName]; dup {
			continue
		}
		seen[safeName] = struct{}{}
		out = append(out, ToolchainVolume{
			Name:       safeName,
			Reference:  ref,
			PullPolicy: strings.TrimSpace(tc.PullPolicy),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SelectToolchains filters global toolchains by requested names and also accepts direct
// `name=ref` entries in requested. When requested is empty, all global toolchains are returned.
func SelectToolchains(global []ToolchainVolume, requested []string) []ToolchainVolume {
	if len(requested) == 0 {
		if len(global) == 0 {
			return nil
		}
		out := make([]ToolchainVolume, len(global))
		copy(out, global)
		return out
	}

	byName := make(map[string]ToolchainVolume, len(global))
	for _, tc := range global {
		safeName := sanitizeToolchainName(tc.Name)
		if safeName == "" {
			safeName = deriveToolchainName(tc.Reference)
		}
		if safeName != "" {
			tc.Name = safeName
			byName[safeName] = tc
		}
	}

	out := make([]ToolchainVolume, 0, len(requested))
	seen := make(map[string]struct{}, len(requested))
	for _, req := range requested {
		req = strings.TrimSpace(req)
		if req == "" {
			continue
		}
		if name, ref, ok := strings.Cut(req, "="); ok {
			safeName := sanitizeToolchainName(name)
			ref = strings.TrimSpace(ref)
			if safeName == "" {
				safeName = deriveToolchainName(ref)
			}
			if safeName == "" || ref == "" {
				continue
			}
			if _, dup := seen[safeName]; dup {
				continue
			}
			seen[safeName] = struct{}{}
			out = append(out, ToolchainVolume{
				Name:      safeName,
				Reference: ref,
			})
			continue
		}
		safeName := sanitizeToolchainName(req)
		if safeName == "" {
			continue
		}
		tc, ok := byName[safeName]
		if !ok {
			continue
		}
		if _, dup := seen[safeName]; dup {
			continue
		}
		seen[safeName] = struct{}{}
		out = append(out, tc)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BuildImageVolumes constructs Kubernetes KEP-4639 ImageVolume volumes, read-only mounts
// at /opt/tc/<name>, and a colon-separated PATH prefix containing /opt/tc/<name>/bin.
func BuildImageVolumes(specs []ToolchainVolume) ([]corev1.Volume, []corev1.VolumeMount, string) {
	if len(specs) == 0 {
		return nil, nil, ""
	}

	vols := make([]corev1.Volume, 0, len(specs))
	mounts := make([]corev1.VolumeMount, 0, len(specs))
	binPaths := make([]string, 0, len(specs))
	seen := make(map[string]struct{}, len(specs))

	for i, spec := range specs {
		ref := strings.TrimSpace(spec.Reference)
		if ref == "" {
			continue
		}
		safeName := sanitizeToolchainName(spec.Name)
		if safeName == "" {
			safeName = deriveToolchainName(ref)
		}
		if safeName == "" {
			safeName = fmt.Sprintf("vol-%d", i)
		}
		if _, dup := seen[safeName]; dup {
			continue
		}
		seen[safeName] = struct{}{}

		volName := "tc-" + safeName
		mountPath := "/opt/tc/" + safeName
		vols = append(vols, corev1.Volume{
			Name: volName,
			VolumeSource: corev1.VolumeSource{
				Image: &corev1.ImageVolumeSource{
					Reference:  ref,
					PullPolicy: normalizePullPolicy(spec.PullPolicy),
				},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      volName,
			MountPath: mountPath,
			ReadOnly:  true,
		})
		binPaths = append(binPaths, mountPath+"/bin")
	}

	if len(vols) == 0 {
		return nil, nil, ""
	}
	return vols, mounts, strings.Join(binPaths, ":")
}

func normalizePullPolicy(raw string) corev1.PullPolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "always":
		return corev1.PullAlways
	case "never":
		return corev1.PullNever
	case "ifnotpresent", "":
		return corev1.PullIfNotPresent
	default:
		return corev1.PullPolicy(strings.TrimSpace(raw))
	}
}

// sanitizeToolchainName produces a valid DNS label suffix suitable for "tc-" + name (<= 63 chars).
func sanitizeToolchainName(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 52 {
		out = strings.TrimRight(out[:52], "-")
	}
	return out
}

func deriveToolchainName(ref string) string {
	// Strip digest then tag, then take last path component.
	base := ref
	if i := strings.IndexByte(base, '@'); i >= 0 {
		base = base[:i]
	}
	if slash := strings.LastIndexByte(base, '/'); slash >= 0 {
		base = base[slash+1:]
	}
	if colon := strings.IndexByte(base, ':'); colon >= 0 {
		base = base[:colon]
	}
	return sanitizeToolchainName(base)
}
