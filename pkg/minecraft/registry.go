package minecraft

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/protometa"
	utils "github.com/discohaus/discopanel/pkg/utils"
)

// Metadata entry for a supported mod loader
type LoaderInfo struct {
	Info *v1.ModLoaderInfo
	*optionsv1.LoaderMeta
}

// Returns the protobuf ModLoader enum value
func (r LoaderInfo) Loader() v1.ModLoader {
	return r.Info.Loader
}

// Registered loaders sorted by category and enum value
var registry []LoaderInfo

var (
	loaderIndex  = map[v1.ModLoader]*LoaderInfo{}
	nameIndex    = map[string]*LoaderInfo{}
	dialectIndex = map[string]*LoaderInfo{}
)

func init() {
	for _, l := range protometa.Values[v1.ModLoader]() {
		meta := protometa.Loader(l)
		exts := slices.Clone(meta.ModExtensions)
		if len(exts) == 0 && meta.ModsDirectory != "" {
			exts = []string{".jar"}
		}
		registry = append(registry, LoaderInfo{
			Info: &v1.ModLoaderInfo{
				Loader:          l,
				Name:            protometa.Name(l),
				DisplayName:     protometa.Label(l),
				Description:     protometa.Desc(l),
				Category:        meta.Category,
				ModsDirectory:   meta.ModsDirectory,
				SupportsMods:    meta.ModsDirectory != "",
				SupportsPlugins: meta.ModsDirectory == "plugins",
				NativeRuntime:   meta.NativeRuntime,
				ModExtensions:   exts,
				Experimental:    meta.Experimental,
			},
			LoaderMeta: meta,
		})
	}
	slices.SortStableFunc(registry, func(a, b LoaderInfo) int {
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		return cmp.Compare(a.Loader(), b.Loader())
	})
	for i := range registry {
		row := &registry[i]
		l := row.Loader()
		loaderIndex[l] = row
		nameIndex[protometa.Name(l)] = row
		if len(row.Dialects) > 0 && row.Dialects[0] == protometa.Name(l) {
			dialectIndex[row.Dialects[0]] = row
		}
	}
}

// Returns the loader defining a manifest dialect
func definingLoader(dialect string) *LoaderInfo {
	return dialectIndex[dialect]
}

// Returns all registered loaders in display order
func Loaders() []LoaderInfo {
	return slices.Clone(registry)
}

// Looks up metadata for a mod loader
func LoaderFor(loader v1.ModLoader) LoaderInfo {
	if row, ok := loaderIndex[loader]; ok {
		return *row
	}
	return LoaderInfo{
		Info: &v1.ModLoaderInfo{
			Loader:      loader,
			Name:        protometa.Name(loader),
			DisplayName: protometa.Label(loader),
			Description: "Unknown mod loader",
			Category:    optionsv1.ModLoaderCategory_MOD_LOADER_CATEGORY_OTHER,
		},
		LoaderMeta: &optionsv1.LoaderMeta{},
	}
}

// Returns the modpack source associated with a loader
func PackSourceFor(loader v1.ModLoader) optionsv1.PackSource {
	if row, ok := loaderIndex[loader]; ok {
		return row.PackSource
	}
	return optionsv1.PackSource_PACK_SOURCE_UNSPECIFIED
}

// Finds the mod loader for a pack source
func LoaderForPackSource(src optionsv1.PackSource) (v1.ModLoader, bool) {
	if src != optionsv1.PackSource_PACK_SOURCE_UNSPECIFIED {
		for i := range registry {
			if registry[i].PackSource == src {
				return registry[i].Loader(), true
			}
		}
	}
	return v1.ModLoader_MOD_LOADER_UNSPECIFIED, false
}

// Parses a loader ID like forge-47.2.0
func CutPackLoaderID(loaderID string) (v1.ModLoader, string, bool) {
	name, version, _ := strings.Cut(loaderID, "-")
	row, ok := nameIndex[strings.ToLower(name)]
	if !ok {
		return v1.ModLoader_MOD_LOADER_UNSPECIFIED, "", false
	}
	return row.Loader(), version, true
}

// Returns names of loaders that define manifest formats
func PackLoaderNames() []string {
	var out []string
	for i := range registry {
		name := protometa.Name(registry[i].Loader())
		if len(registry[i].Dialects) > 0 && registry[i].Dialects[0] == name {
			out = append(out, name)
		}
	}
	return out
}

// Returns the mods storage path for a server
func GetModsPath(serverDataPath string, loader v1.ModLoader) string {
	dir := LoaderFor(loader).ModsDirectory
	if dir == "" {
		return ""
	}
	return filepath.Join(serverDataPath, dir)
}

// Reports whether a loader runs a native binary without Java
func IsNativeLoader(loader v1.ModLoader) bool {
	if row, ok := loaderIndex[loader]; ok {
		return row.NativeRuntime
	}
	return false
}

// Returns accepted mod or plugin file extensions for a loader
func ModExtensionsFor(loader v1.ModLoader) []string {
	if row, ok := loaderIndex[loader]; ok {
		return slices.Clone(row.Info.ModExtensions)
	}
	return nil
}

// Reports whether a filename is a valid mod or plugin file for the loader
func IsValidModFile(filename string, loader v1.ModLoader) bool {
	exts := ModExtensionsFor(loader)
	if len(exts) == 0 {
		return false
	}
	ext := filepath.Ext(filename)
	for _, allowed := range exts {
		if strings.EqualFold(ext, allowed) {
			return true
		}
	}
	return false
}

// Minimum fuzzy match score for modpack loader detection
const modpackLoaderMatchThreshold = 0.6

// Infers mod loader from candidate strings using fuzzy matching
func DetectModpackLoader(candidates ...string) (v1.ModLoader, bool) {
	best := ""
	bestScore := 0.0
	for _, c := range candidates {
		if m, ok := utils.Best(c, PackLoaderNames()); ok && m.Score > bestScore {
			best, bestScore = m.Value, m.Score
		}
	}
	if best == "" || bestScore < modpackLoaderMatchThreshold {
		return v1.ModLoader_MOD_LOADER_UNSPECIFIED, false
	}
	return nameIndex[best].Loader(), true
}
