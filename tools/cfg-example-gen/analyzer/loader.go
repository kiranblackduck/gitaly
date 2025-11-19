package analyzer

import (
	"fmt"
	"strings"

	"golang.org/x/tools/go/packages"
)

type packageInfo struct {
	pkg     *packages.Package
	structs map[string]*structInfo
}

type PackageLoadError struct {
	errors map[string][]packages.Error
}

func (e *PackageLoadError) Error() string {
	var sb strings.Builder

	for pkg, errs := range e.errors {
		sb.WriteString(fmt.Sprintf("errors in pkg %q:\n", pkg))

		for _, err := range errs {
			sb.WriteString(fmt.Sprintf("%v\n", err))
		}
	}

	return sb.String()
}

type Loader struct {
	pkgCache   map[string]*packageInfo
	projectDir string
}

func NewLoader(projectDir string) *Loader {
	return &Loader{
		pkgCache:   make(map[string]*packageInfo),
		projectDir: projectDir,
	}
}

func (l *Loader) addPkgs(pkgs ...*packages.Package) {
	for _, pkg := range pkgs {
		if _, ok := l.pkgCache[pkg.PkgPath]; !ok {
			l.pkgCache[pkg.PkgPath] = &packageInfo{
				pkg:     pkg,
				structs: make(map[string]*structInfo),
			}
		}
	}
}

func (l *Loader) addStructs(pkgPath string, structInfos ...*structInfo) error {
	packageInfo := l.pkgCache[pkgPath]

	if packageInfo == nil {
		return fmt.Errorf("pkg %q not found", pkgPath)
	}

	for _, si := range structInfos {
		packageInfo.structs[si.name] = si
	}

	return nil
}

func (l *Loader) GetStructFromCache(pkgPath, structName string) (*structInfo, bool) {
	packageInfo := l.pkgCache[pkgPath]

	if packageInfo == nil {
		return nil, false
	}

	si, ok := packageInfo.structs[structName]

	return si, ok
}

func (l *Loader) Print() {
	for pkg, pkgInfo := range l.pkgCache {
		fmt.Printf("Output:\n[%s]\n", pkg)
		for s := range pkgInfo.structs {
			fmt.Printf("- %s\n", s)
		}
	}
}

func (l *Loader) loadPackages(patterns ...string) ([]*packages.Package, error) {
	cfg := &packages.Config{
		Dir:   l.projectDir,
		Tests: false,
		Mode:  packages.LoadSyntax,
	}

	pkgsToLoad := make([]string, 0, len(patterns))
	loadedPkgs := make([]*packages.Package, 0, len(patterns))

	for _, pattern := range patterns {
		if pkgInfo, ok := l.pkgCache[pattern]; !ok {
			pkgsToLoad = append(pkgsToLoad, pattern)
			continue
		} else {
			loadedPkgs = append(loadedPkgs, pkgInfo.pkg)
		}
	}

	pkgs, err := packages.Load(cfg, pkgsToLoad...)
	if err != nil {
		return nil, err
	}

	// Don't proceed until all packages are loaded without any errors.
	pkgErr := &PackageLoadError{
		errors: make(map[string][]packages.Error),
	}

	for _, pkg := range pkgs {
		if len(pkg.Errors) > 0 {
			pkgErr.errors[pkg.PkgPath] = pkg.Errors
		}
	}

	if len(pkgErr.errors) > 0 {
		return nil, pkgErr
	}

	l.addPkgs(pkgs...)

	return append(pkgs, loadedPkgs...), nil
}
