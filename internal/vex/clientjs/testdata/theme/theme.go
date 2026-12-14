// Package theme has the styles of the test components.
package theme

import (
	"fmt"
	"strings"

	"github.com/newoxanamerym/GoVex/pkg/styles"
)

var (
	Card = styles.Style{Padding: styles.Px(16), Radius: styles.Px(12), Hover: &styles.Style{Display: "block"}}
	Row  = styles.Style{Display: "flex", Gap: styles.Px(8)}

	LiveDotPill, DemoInput, SmallBtn, SmallPrimaryBtn, Chip, ChipRemoveBtn, DemoLabel, DemoNumInput, DemoStatBox = Card, Card, Card, Card, Card, Card, Card, Card, Card

	DemoHeader, DemoTitle, DemoStatRow, DemoStatLabel, DemoStatVal, DemoRow, ChipList = Row, Row, Row, Row, Row, Row, Row
)

// Level prints as a word, which the browser version must not turn into a number.
type Level int

func (l Level) String() string { return [...]string{"low", "high"}[l] }

// Slug runs on the server.
func Slug(s string) string { return strings.ToLower(fmt.Sprint(s)) }
