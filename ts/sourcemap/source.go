package sourcemap

import (
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/tspath"
)

type Source interface {
	Text() string
	FileName() tspath.RootedFilePath
	ECMALineMap() []core.TextPos
}
