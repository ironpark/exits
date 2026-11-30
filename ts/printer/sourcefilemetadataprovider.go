package printer

import (
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/tspath"
)

type SourceFileMetaDataProvider interface {
	GetSourceFileMetaData(path tspath.PathKey) *ast.SourceFileMetaData
}
