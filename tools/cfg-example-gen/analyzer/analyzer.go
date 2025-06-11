package analyzer

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type StructNotFoundError struct {
	Package string
	Missing []string
}

func (e *StructNotFoundError) Error() string {
	return fmt.Sprintf("structs not found in package %q: %s", e.Package, strings.Join(e.Missing, ", "))
}

type Analyzer struct {
	pkg    *packages.Package
	loader *Loader
}

func NewAnalyzer(loader *Loader, targetPkg string, extra ...string) (*Analyzer, error) {
	pkgs, err := loader.loadPackages(append(extra, targetPkg)...)
	if err != nil {
		return nil, fmt.Errorf("failed to load packages: %w", err)
	}

	analyzer := &Analyzer{
		loader: loader,
	}

	for _, pkg := range pkgs {
		if pkg.PkgPath == targetPkg {
			analyzer.pkg = pkg
			break
		}
	}

	if analyzer.pkg == nil {
		return nil, fmt.Errorf("package %q not found", targetPkg)
	}

	return analyzer, nil
}

func (a *Analyzer) LoadStructs(targetStructs ...string) (map[string]*structInfo, error) {
	structInfoMap := make(map[string]*structInfo)
	var structsToFind []string

	for _, ts := range targetStructs {
		if si, ok := a.loader.GetStructFromCache(a.pkg.PkgPath, ts); ok {
			structInfoMap[ts] = si
		} else {
			structsToFind = append(structsToFind, ts)
		}
	}

	typeSpecs, err := a.findStructTypeSpecs(structsToFind...)
	if err != nil {
		return nil, fmt.Errorf("failed to find struct: %w", err)
	}

	for target, typeSpec := range typeSpecs {
		structType, ok := typeSpec.Type.(*ast.StructType)
		if !ok {
			return nil, fmt.Errorf("%q is not a struct", target)
		}

		structInfo, err := a.parseStruct(structType, typeSpec, target)
		if err != nil {
			return nil, fmt.Errorf("failed to parse struct %q in package %q: %w", target, a.pkg.PkgPath, err)
		}

		err = a.loader.addStructs(a.pkg.PkgPath, structInfo)
		if err != nil {
			return nil, fmt.Errorf("caching failed: %w", err)
		}

		structInfoMap[target] = structInfo

		_, err = a.LoadStructs(structInfo.structRefs...)
		if err != nil {
			return nil, err
		}

		err = a.LoadCrossReferencedPackages(structInfo)
		if err != nil {
			return nil, err
		}
	}

	return structInfoMap, nil
}

func (a *Analyzer) findStructTypeSpecs(structNames ...string) (map[string]*ast.TypeSpec, error) {
	if len(structNames) == 0 {
		return make(map[string]*ast.TypeSpec), nil
	}

	structSpecs := make(map[string]*ast.TypeSpec)

	targetSet := make(map[string]struct{}, len(structNames))
	for _, target := range structNames {
		targetSet[target] = struct{}{}
	}

	for _, file := range a.pkg.Syntax {
		for _, decl := range file.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.TYPE {
				continue
			}

			for _, spec := range genDecl.Specs {
				typeSpec, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}

				if _, ok := targetSet[typeSpec.Name.Name]; ok {
					if _, ok := typeSpec.Type.(*ast.StructType); !ok {
						return nil, fmt.Errorf("target %q is not a struct", typeSpec.Name.Name)
					}

					structSpecs[typeSpec.Name.Name] = typeSpec
					delete(targetSet, typeSpec.Name.Name)

					if len(targetSet) == 0 {
						return structSpecs, nil
					}
				}
			}

		}
	}

	if len(targetSet) == 0 {
		return structSpecs, nil
	}

	missing := make([]string, 0, len(targetSet))
	for target := range targetSet {
		missing = append(missing, target)
	}
	sort.Strings(missing)

	return nil, &StructNotFoundError{
		Package: a.pkg.PkgPath,
		Missing: missing,
	}
}

func (a *Analyzer) parseStruct(structType *ast.StructType, typeSpec *ast.TypeSpec, name string) (*structInfo, error) {
	structInfo := &structInfo{
		typeSpec:           typeSpec.Name,
		structType:         structType,
		name:               name,
		comments:           make(map[string]string, len(structType.Fields.List)),
		tags:               make(map[string]structTag),
		structRefs:         make([]string, 0),
		crossPkgStructRefs: make(map[string][]string),
	}

	if typeSpec.Doc != nil {
		structInfo.doc = typeSpec.Doc.Text()
	}

	obj, ok := a.pkg.TypesInfo.Defs[typeSpec.Name]
	if !ok || obj == nil {
		return nil, fmt.Errorf("type info not found for %q", typeSpec.Name.Name)
	}

	if _, ok := obj.Type().Underlying().(*types.Struct); !ok {
		return nil, fmt.Errorf("%q is not a struct", name)
	}

	for _, field := range structType.Fields.List {
		// Embedded fields are not handled
		if len(field.Names) == 0 {
			continue
		}

		// Assumes field has only single name
		fn := field.Names[0]

		if field.Doc != nil {
			structInfo.comments[fn.Name] = field.Doc.Text()
		}

		if field.Tag != nil {
			structInfo.tags[fn.Name] = structTag(field.Tag.Value)
		}

		typeField := a.pkg.TypesInfo.Defs[fn]
		if typeField == nil {
			return nil, fmt.Errorf("failed to get type information for field %q", fn.Name)
		}
		a.indexReferences(typeField.Type(), structInfo)
	}

	return structInfo, nil
}

func (a *Analyzer) indexReferences(field types.Type, structInfo *structInfo) {
	switch t := field.(type) {
	case *types.Pointer:
		field = t.Elem()
	case *types.Slice:
		field = t.Elem()
	case *types.Map:
		field = t.Elem()
	case *types.Array:
		field = t.Elem()
	}

	switch t := field.(type) {
	case *types.Named:
		objPack := t.Obj().Pkg()

		if _, ok := t.Underlying().(*types.Struct); !ok {
			return
		}

		if objPack == nil {
			return
		} else if objPack.Path() == a.pkg.PkgPath {
			structInfo.structRefs = append(structInfo.structRefs, t.Obj().Name())
		} else {
			pkgPath := objPack.Path()
			targetName := t.Obj().Name()

			if !slices.Contains(structInfo.crossPkgStructRefs[pkgPath], targetName) {
				structInfo.crossPkgStructRefs[pkgPath] = append(structInfo.crossPkgStructRefs[pkgPath], targetName)
			}
		}
	}
}

func (a *Analyzer) LoadCrossReferencedPackages(structInfo *structInfo) error {
	pkgPaths := make([]string, 0, len(structInfo.crossPkgStructRefs))
	for pkgPath := range structInfo.crossPkgStructRefs {
		pkgPaths = append(pkgPaths, pkgPath)
	}

	pkgs, err := a.loader.loadPackages(pkgPaths...)
	if err != nil {
		return fmt.Errorf("failed to load packages: %w", err)
	}

	for _, pkg := range pkgs {
		analyzer := Analyzer{
			loader: a.loader,
			pkg:    pkg,
		}

		_, err := analyzer.LoadStructs(structInfo.crossPkgStructRefs[pkg.PkgPath]...)
		if err != nil {
			return err
		}
	}

	return nil
}
