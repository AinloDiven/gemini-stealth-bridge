package gemini

import (
	"strings"
	"testing"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
)

func TestExtractAndSanitizeEntityCardsAndStreamingTail(t *testing.T) {
	t.Run("standalone_card_line_removed_cleanly", func(t *testing.T) {
		raw := "人家本来就不指望靠卖勺子走量。\n\n<EntityCard entity_id=\"11021097002740021797\" entity_type=\"product\" title=\"Prada Serving Spoon - Gold/silver\"/>\n这就是那把 Prada Serving Spoon - Gold/silver，海外定价差不多 170 美元。"
		clean, cards := ExtractAndSanitizeEntityCards(raw)
		want := "人家本来就不指望靠卖勺子走量。\n\n这就是那把 Prada Serving Spoon - Gold/silver，海外定价差不多 170 美元。"
		if clean != want {
			t.Fatalf("clean = %q, want %q", clean, want)
		}
		if len(cards) != 1 || cards[0].EntityID != "11021097002740021797" || cards[0].EntityType != "product" || cards[0].Title != "Prada Serving Spoon - Gold/silver" {
			t.Fatalf("unexpected cards: %+v", cards)
		}
	})

	t.Run("inline_mid_sentence_tag_replaced_with_title", func(t *testing.T) {
		raw := "你可以看看 <EntityCard entity_id=\"999\" entity_type=\"product\" title=\"Prada Spoon\"/> 这款。"
		clean, cards := ExtractAndSanitizeEntityCards(raw)
		if clean != "你可以看看 Prada Spoon 这款。" {
			t.Fatalf("clean = %q", clean)
		}
		if len(cards) != 1 || cards[0].EntityID != "999" {
			t.Fatalf("cards = %+v", cards)
		}
	})

	t.Run("streaming_prefix_stays_monotonic_across_partial_and_complete_tag", func(t *testing.T) {
		chunk1 := "走量。\n\n<Entity"
		v1 := TrimUnstableStreamTail(chunk1)
		if v1 != "走量。" {
			t.Fatalf("v1 = %q, want %q", v1, "走量。")
		}

		chunk2 := "走量。\n\n<EntityCard entity_id=\"1102\" title=\"Prada\""
		v2 := TrimUnstableStreamTail(chunk2)
		if v2 != "走量。" {
			t.Fatalf("v2 = %q, want %q", v2, "走量。")
		}

		chunk3, _ := ExtractAndSanitizeEntityCards("走量。\n\n<EntityCard entity_id=\"1102\" title=\"Prada\"/>")
		if chunk3 != "走量。" {
			t.Fatalf("chunk3 = %q, want %q", chunk3, "走量。")
		}

		chunk4, _ := ExtractAndSanitizeEntityCards("走量。\n\n<EntityCard entity_id=\"1102\" title=\"Prada\"/>\n这就是那把勺子。")
		if !strings.HasPrefix(chunk4, v1) || !strings.HasPrefix(chunk4, chunk3) {
			t.Fatalf("prefix broken: v1=%q chunk3=%q chunk4=%q", v1, chunk3, chunk4)
		}
	})
}

func TestParseWebChannelEntityCardsFromF13F16(t *testing.T) {
	shopURL := "https://google.com/search?q=Serving+spoon&prds=productid%3A11021097002740021797&ibp=oshop"
	thumbURL := "https://encrypted-tbn1.gstatic.com/shopping?q=tbn:ANd9GcTest"

	var top proto.Writer
	top.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, 7)
		m2.Message(7, func(m7 *proto.Writer) {
			m7.Message(1, func(m1 *proto.Writer) {
				m1.Message(4, func(m4 *proto.Writer) {
					m4.Message(4, func(m44 *proto.Writer) {
						m44.Message(2, func(ids *proto.Writer) {
							ids.String(1, "c_shop")
							ids.String(2, "r_shop")
						})
						m44.Message(5, func(f5 *proto.Writer) {
							f5.String(1, "rc_shop")
							f5.Message(2, func(b2 *proto.Writer) {
								b2.String(1, "介绍如下。\n\n<EntityCard entity_id=\"11021097002740021797\" entity_type=\"product\" title=\"Prada Serving Spoon - Gold/silver\"/>\n定价 170 美元。")
							})
							f5.Message(9, func(b9 *proto.Writer) { b9.Uint(1, 2) })
							f5.Message(13, func(f13 *proto.Writer) {
								f13.Message(16, func(entry *proto.Writer) {
									entry.Message(1, func(e1 *proto.Writer) {
										e1.String(1, "http://googleusercontent.com/shopping_content/12582424127169296909")
									})
									entry.Message(4, func(prod *proto.Writer) {
										prod.String(11, "Serving spoon")
										prod.String(13, shopURL)
										prod.String(14, "$170.00")
										prod.String(20, "11021097002740021797")
										prod.String(21, "Prada")
										prod.Message(27, func(p27 *proto.Writer) {
											p27.String(1, "11021097002740021797")
											p27.Message(3, func(p27_3 *proto.Writer) {
												p27_3.String(1, thumbURL)
											})
										})
										prod.String(28, "Editorialist")
									})
								})
								f13.Message(16, func(entry2 *proto.Writer) {
									entry2.Message(1, func(e1 *proto.Writer) {
										e1.String(1, "http://googleusercontent.com/shopping_content/0_link")
									})
									entry2.String(9, "Prada Serving Spoon - Gold/silver")
								})
							})
						})
					})
				})
			})
		})
	})

	u, ok := ParseWebChannelPayload(top.Bytes())
	if !ok {
		t.Fatal("ParseWebChannelPayload returned ok=false")
	}
	if len(u.EntityCards) != 1 {
		t.Fatalf("expected 1 EntityCard from f13.f16, got %+v", u.EntityCards)
	}
	got := u.EntityCards[0]
	if got.EntityID != "11021097002740021797" || got.Title != "Prada Serving Spoon - Gold/silver" ||
		got.URL != shopURL || got.Price != "$170.00" || got.Brand != "Prada" ||
		got.Merchant != "Editorialist" || got.ThumbnailURL != thumbURL || got.EntityType != "product" {
		t.Fatalf("unexpected parsed EntityCard: %+v", got)
	}
}
