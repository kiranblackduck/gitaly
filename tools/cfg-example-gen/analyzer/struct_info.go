package analyzer

import (
	"go/ast"
	"reflect"
	"strings"
)

type structInfo struct {
	structType         *ast.StructType
	doc                string
	typeSpec           *ast.Ident
	name               string
	comments           map[string]string
	tags               map[string]structTag
	structRefs         []string
	crossPkgStructRefs map[string][]string
}

type structTag string

func (st structTag) Get(key string) ([]string, bool) {
	value, ok := reflect.StructTag(st).Lookup(key)
	if !ok {
		return nil, false
	}

	return strings.Split(value, ","), true
}
