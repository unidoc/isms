package export

import "testing"

// A quote's blocks sit narrower than the quote: the picture a block holds must
// leave the bar, the text margin and the cell's padding, at every depth.
func TestQuoteCtxLeavesRoomForPictures(t *testing.T) {
	const level = quoteTakesPt + cellPaddingPt
	top := quoteCtx(ctx{})
	if top.indent != 0 || top.inset != level || top.width != 0 {
		t.Errorf("top level quote: %+v", top)
	}
	inList := quoteCtx(ctx{indent: 17, inList: true})
	if inList.indent != 0 || inList.inset != 17+level || !inList.inList {
		t.Errorf("quote in a list: %+v", inList)
	}
	if nested := quoteCtx(top); nested.inset != 2*level {
		t.Errorf("quote in a quote: %+v", nested)
	}
	cell := quoteCtx(ctx{width: 200, indent: 10})
	if cell.width != 200-10-quoteTakesPt || cell.inset != 0 {
		t.Errorf("quote in a cell: %+v", cell)
	}
}

// Each nested quote adds its bottom margin below a block, which a page-tall
// picture must leave.
func TestQuoteCtxCountsNestedQuoteMargins(t *testing.T) {
	one := quoteCtx(ctx{})
	two := quoteCtx(one)
	three := quoteCtx(two)
	if one.vinset != 0 || two.vinset != paraGap || three.vinset != 2*paraGap {
		t.Errorf("vinset by depth: %v %v %v", one.vinset, two.vinset, three.vinset)
	}
}
