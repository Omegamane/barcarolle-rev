package prepare

// The screens the phone never downloaded, each built from parts of a cached one. The client builds a screen
// by loading a prefab and finding its children by name (each View's s_GameObjectNameArray in the client's
// code); most of what a screen shows is added at run time (tab groups, list cells, buttons), so a prefab with
// the right names, the right layout components and a sensible layout is enough. The names a View looks up are
// in the comments.

import (
	"fmt"
	"maps"
)

type size = [2]float64

func grid(pad M, cellW, cellH, gapX, gapY float64, columns int) M {
	return M{"m_Padding": pad, "m_CellSize": xy(cellW, cellH), "m_Spacing": xy(gapX, gapY),
		"m_Constraint": 1, "m_ConstraintCount": columns}
}

// itemTop is ui/item/top, ItemMainView (the item list): ItemScrollView, ItemTabNode (its tabs are added at run
// time) and ContentViewNode (reward cards, placed by its layout group). From the present screen, without its
// character, receive-all button and "no item" text; the list as wide as the screen, with the grid of the
// owned-materials list (110x134 cards).
func itemTop(c *clone) Bundle {
	root := "ItemMainView"
	c.remove("PresentMainView", "NpcCharacterViewNode", "ButtonBaseImage", "NoItemText")
	c.rename("PresentMainView", root, "")
	c.rename("PresentTabNode", "ItemTabNode", root)
	c.rename("PresentScrollView", "ItemScrollView", root)
	c.rename("PresentListViewNode", "ItemListViewNode", root)
	c.rename("PresetListView", "ItemListView", root)
	const w, h = 1040, 498
	c.rect("ItemListViewNode", root, R{"pos": {0, -55}, "size": {w, h}})
	for _, n := range []string{"ItemListView", "BackgroundImage", "ItemScrollView"} {
		c.rect(n, root, R{"size": {w, h}})
	}
	c.rect("ItemTabNode", root, R{"pos": {-w/2 + 150, 214}})
	c.presentGrid(root, grid(padding(17, 0, 20, 20), 110, 134, 14, 16, 8)) // 17 + 8*110 + 7*14 = 995 of w - 30
	return c.save("ui/item/top.assetbundle", c.prefab("ui/item/top/itemmainview.prefab", root))
}

// presentGrid gives a list made from the present screen's a grid: that of its receive-all popup.
func (c *clone) presentGrid(root string, fields M) {
	g := c.comp(c.find("ContentViewNode", "PresentRecieveAllPopupContentView"), "GridLayoutGroup")
	c.moveComponent(g, c.find("ContentViewNode", root), "VerticalLayoutGroup")
	maps.Copy(c.edit(g), fields)
}

// inputPopup is the content of a text-input popup (the frame, title and OK/cancel buttons come from the common
// popup). The View looks up one UIInputField by name and only sets and reads its text, so the prefab's
// m_CharacterLimit is the only length limit (guessed). From the present screen's receive-all popup, its scroll
// list removed; its box becomes the input field, with two copies of the message as Text and Placeholder.
func inputPopup(c *clone, path, root, name, hint, placeholder string, limit int, multiLine bool) Bundle {
	c.rename("PresentRecieveAllPopupContentView", root, "")
	c.remove(root, "ScrollView")
	c.rename("ScrollBaseImage", name, root)
	boxH, align, lineType := 64.0, 3, 0
	if multiLine {
		boxH, align, lineType = 170, 0, 1
	}
	rootH := 200 + boxH
	c.rect(root, "", R{"size": {646, rootH}})
	c.set(root, "", "LayoutElement", M{"m_MinWidth": 646, "m_MinHeight": rootH})
	c.rect("BaseNode", root, R{"pos": {0, 0}, "size": {567, rootH - 40}})
	c.rect("MessageText", root, R{"pos": {0, boxH/2 + 30}, "size": {540, 60}})
	c.rect(name, root, R{"pos": {0, -30}, "size": {540, boxH}})
	msg, box := c.find("MessageText", root), c.find(name, root)
	text, ph := c.clone(msg, box, "Text", -1), c.clone(msg, box, "Placeholder", -1)
	grey := rgba(0.3, 0.3, 0.3, 1)
	for _, e := range []struct {
		g     int64
		text  string
		color M
	}{{msg, hint, grey}, {text, "", grey}, {ph, placeholder, with(grey, "a", 0.5)}} {
		d := c.text(e.g, "")
		maps.Copy(d, M{"m_Text": e.text, "m_Color": e.color, "m_FontStylePattern": 16})
		font := sub(d, "m_FontData")
		maps.Copy(font, M{"m_FontSize": 23, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 0})
		if e.g != msg {
			maps.Copy(font, M{"m_Alignment": align, "m_RichText": 0})
			c.rect(e.g, "", fill(size{-36, -20}))
		}
	}
	c.addInputField(box, text, ph, limit, lineType)
	return c.save(path+".assetbundle", c.prefab(path+"/"+lower(root)+".prefab", root))
}

// partyNameEdit is the party rename popup: PartyNameInputField.
func partyNameEdit(c *clone) Bundle {
	return inputPopup(c, "ui/partyedit/name_edit", "PartyNameEditPopupContentView", "PartyNameInputField",
		"パーティ名を入力してください（10文字まで）", "パーティ名", 10, false)
}

// userNameEdit is the profile's name popup: UserNameInputField.
func userNameEdit(c *clone) Bundle {
	return inputPopup(c, "ui/profile/user_name_edit", "UserNameEditPopupContentView", "UserNameInputField",
		"ユーザー名を入力してください（10文字まで）", "ユーザー名", 10, false)
}

// commentEdit is the profile's comment popup: CommentInputField. 70 = ProfileMainView's
// COMMENT_ONE_ROW_MAX_NUM 14 x COMMENT_ROW_COUNT_NUM 5 (how much it shows).
func commentEdit(c *clone) Bundle {
	return inputPopup(c, "ui/profile/comment_edit", "ProfileCommentEditPopupContentView", "CommentInputField",
		"コメントを入力してください（70文字まで）", "コメント", 70, true)
}

const infoBox = 5380001183062609500 // global: popup_info_box, a framed pale box

// userTitleSelect is ui/profile/usertitle_select: ProfileUserTitleSelectMainView (UserTitleScrollView,
// ContentViewNode, ButtonViewNode: the decision button is created under it) and its list cell
// ProfileUserTitleSelectPlateView (button BaseImage; text UserTitleText; SettingIconImage, the title in use;
// FocusImage, the selected one). Laid out like the user-icon screen, in two columns. From the present screen
// and its plate.
func userTitleSelect(c *clone) Bundle {
	root, plate := "ProfileUserTitleSelectMainView", "ProfileUserTitleSelectPlateView"
	c.rename("PresentMainView", root, "")
	c.remove(root, "NpcCharacterViewNode", "PresentTabNode", "NoItemText")
	c.rename("PresentScrollView", "UserTitleScrollView", root)
	c.rename("AllReceiveButtonNode", "ButtonViewNode", root)
	const w, h = 1020, 495
	c.rect("PresentListViewNode", root, R{"pos": {0, -54.5}, "size": {w, h}})
	for _, n := range []string{"PresetListView", "BackgroundImage", "UserTitleScrollView"} {
		c.rect(n, root, R{"size": {w, h}})
	}
	c.rect("ButtonBaseImage", root, R{"pos": {0, -265}})
	c.rect("ButtonViewNode", root, R{"size": {170, 56}})
	c.presentGrid(root, grid(padding(15, 0, 16, 16), 480, 70, 20, 12, 2))

	c.rename("PresentPlateView", plate, "")
	c.rect(plate, "", R{"size": {480, 70}})
	// BaseImage: the receive button on the pale info box.
	c.reparent("ReceiveButton", plate, plate)
	c.rename("ReceiveButton", "BaseImage", plate)
	c.remove(plate, "ReceiveButtonFixText")
	c.rect("BaseImage", plate, fill(size{}))
	c.set("BaseImage", plate, "Image", M{"m_Sprite": ppExt(2, infoBox)}) // 2: global
	// FocusImage: an orange tint over the box (no raycast, so taps reach BaseImage).
	tag := c.find("TimeLimitBaseImage", plate)
	focus := c.clone(tag, plate, "FocusImage", -1)
	c.clear(focus)
	c.rect(focus, "", fill(size{}))
	c.set(focus, "", "Image", M{"m_Sprite": ppExt(2, infoBox), "m_Color": rgba(1, 0.62, 0.1, 0.45), "m_RaycastTarget": 0})
	// UserTitleText: plain grey text.
	c.reparent("PresentContentText", plate, plate)
	c.rename("PresentContentText", "UserTitleText", plate)
	c.rect("UserTitleText", plate, anchored(0, 0, 1, 1, size{-40, 0}, size{-120, -10}).at(0.5, 0.5))
	d := c.text("UserTitleText", plate)
	maps.Copy(d, M{"m_Text": "", "m_FontStylePattern": 16, "m_RaycastTarget": 0})
	maps.Copy(sub(d, "m_FontData"), M{"m_FontSize": 22, "m_MaxSize": 22, "m_MinSize": 12, "m_BestFit": 1, "m_Alignment": 3})
	// SettingIconImage: the pink tag with 設定中, at the right end.
	c.reparent(tag, plate, "")
	c.rename(tag, "SettingIconImage", "")
	c.remove(plate, "TimeLimitValueText")
	c.rect(tag, "", anchored(1, 0.5, 1, 0.5, size{-60, 0}, size{100, 26}))
	c.rect("TimeLimitFixText", plate, anchored(0, 0, 1, 1, size{}, size{}))
	d = c.text("TimeLimitFixText", plate)
	d["m_Text"] = "設定中"
	sub(d, "m_FontData")["m_Alignment"] = 4
	c.remove(plate, "BackGround", "BaseNode")
	const base = "ui/profile/usertitle_select"
	return c.save(base+".assetbundle", c.prefab(base+"/profileusertitleselectmainview.prefab", root),
		c.prefab(base+"/profileusertitleselectplateview.prefab", plate))
}

// partyAutoEdit is ui/partyedit/auto_edit, AutoPartyEditPopupView: button CloseButton; ManaButtonGroup and
// StatusButtonGroup (toggles are added under them and joined to the group's ToggleGroup: one element of 6,
// one status of 4); PopupBaseButtonViewNode. From the unit sort popup: its sort section twice, without the
// filter section and the reset button.
func partyAutoEdit(c *clone) Bundle {
	root := "AutoPartyEditPopupView"
	c.rename("UIUnitSortPopupView", root, "")
	c.remove(root, "FilterBackgroundImage", "ResetButton")
	mana := c.find("SortBackgroundImage", root)
	status := c.clone(mana, c.find("BackgroundImage", root), "StatusBackgroundImage", 1)
	c.rename(mana, "ManaBackgroundImage", "")
	for _, s := range []struct {
		g            int64
		group, title string
	}{{mana, "ManaButtonGroup", "属性"}, {status, "StatusButtonGroup", "ステータス"}} {
		kids := c.children(s.g) // the title's box, the buttons
		c.rename(kids[1], s.group, "")
		c.text(c.children(kids[0])[0], "")["m_Text"] = s.title
	}
	return c.save("ui/partyedit/auto_edit.assetbundle", c.prefab("ui/partyedit/auto_edit/autopartyeditpopupview.prefab", root))
}

// textLike is a copy of a UIText under parent, placed from its centre.
func (c *clone) textLike(src int64, parent ref, name, text string, pos, size size, align int, px, py float64) int64 {
	g := c.clone(src, parent, name, -1)
	c.clear(g)
	c.rect(g, "", anchored(0.5, 0.5, 0.5, 0.5, pos, size).at(px, py))
	d := c.text(g, "")
	d["m_Text"] = text
	sub(d, "m_FontData")["m_Alignment"] = align
	return g
}

// recipeSale is ui/tanzo/recipe_sale (forging: sell recipes): TanzoRecipeSaleMainView (button
// AutoSelectSettingButton; texts Rare1..5NumText, GameMoneyNumText, AutoSelectRarityText; objects
// TanzoRecipeInfoPlateListViewNode, AutoSelectButtonViewNode, DecisionButtonViewNode) and the list
// TanzoRecipeInfoPlateListSaleView. From the equipment sale screen, without tabs, the list 40 px shorter, plus
// a row with the number selected per rarity and the gold to get.
func recipeSale(c *clone) Bundle {
	root, lst, popup := "TanzoRecipeSaleMainView", "TanzoRecipeInfoPlateListSaleView", "EquipSaleConfirmationPopupContentView"
	c.rename("EquipSaleMainView", root, "")
	c.rename("EquipmentCardSaleListView", lst, "")
	c.remove(root, "EquipmentTabNode")
	c.rename("EquipmentListViewNode", "TanzoRecipeInfoPlateListViewNode", root)
	c.rename("AutoSelectButtonNode", "AutoSelectButtonViewNode", root)
	c.rename("DecisionButtonNode", "DecisionButtonViewNode", root)
	c.rect("TanzoRecipeInfoPlateListViewNode", root, R{"pos": {0, -6}, "size": {998, 400}})
	c.rect(lst, "", R{"size": {998, 400}})
	c.rect("BackgroundImage", lst, R{"size": {998, 400}})
	c.set("ContentViewNode", lst, "GridLayoutGroup", grid(padding(8, 0, 7, 7), 235, 160, 8, 8, 4))
	src := c.find("DescriptionText", lst)
	c.text(src, "")["m_Text"] = "売却したいレシピを選択してください。"

	panel := c.clone(c.find("InfoBase", popup), root, "SaleInfoBase", -1)
	c.clear(panel)
	c.rect(panel, "", centre(size{0, -226}, size{998, 34}))
	label := func(name, text string, x, w float64, align int) {
		c.textLike(src, panel, name, text, size{x, 0}, size{w, 24}, align, 0, 0.5)
	}
	for i := 1; i <= 5; i++ {
		x := float64(-480 + (i-1)*125)
		label(fmt.Sprintf("Rare%dFixedText", i), fmt.Sprintf("★%d", i), x, 40, 3)
		label(fmt.Sprintf("Rare%dNumText", i), "0", x+42, 70, 3)
	}
	gold := c.clone(c.find("GoldIconImage", popup), panel, "GoldIconImage", -1)
	c.rect(gold, "", anchored(0.5, 0.5, 0.5, 0.5, size{170, 0}, size{30, 31}))
	label("GoldFixedText", "獲得ゴールド", 192, 130, 3)
	label("GameMoneyNumText", "0", 330, 150, 5)
	const base = "ui/tanzo/recipe_sale"
	return c.save(base+".assetbundle", c.prefab(base+"/tanzorecipesalemainview.prefab", root),
		c.prefab(base+"/tanzorecipeinfoplatelistsaleview.prefab", lst))
}

// recipeSaleConfirm is ui/tanzo/popup/recipe_sale_confirm_popup: texts PrevNumText, NextNumText (gold before
// and after) and MessageText. From the equipment sale's popup, without its count and warnings.
func recipeSaleConfirm(c *clone) Bundle {
	root := "TanzoRecipeSaleConfirmPopupContentView"
	c.rename("EquipSaleConfirmationPopupContentView", root, "")
	c.remove(root, "SaleNumText", "WarningMessageGroup")
	c.rename("CurrentMoneyParamText", "PrevNumText", root)
	c.rename("ConsumedMoneyParamText", "NextNumText", root)
	c.text("FixedText", root)["m_Text"] = "所持ゴールド"
	c.set(root, "", "LayoutElement", M{"m_MinHeight": 300})
	const base = "ui/tanzo/popup/recipe_sale_confirm_popup"
	return c.save(base+".assetbundle", c.prefab(base+"/tanzorecipesaleconfirmpopupcontentview.prefab", root))
}

// rankingRewardList is ui/quest/event/ranking/popup/reward_list, three prefabs.
// QuestRankingEventRewardListPopupMainView: button WindowCloseButton; toggles RankingRewardToggle,
// ScoreRewardToggle; objects ScrollView, ContentViewNode, SelfRankingOrderGroup, SelfScoreGroup (one shown per
// tab); texts SelfOrderNumText, SelfScoreNumText (it also looks up OrderNumText, OrderTopNumText and
// OrderBottomNumText but never sets them: left out).
// QuestRankingEventRewardListPlateView, one bracket: image BackgroundImage (the client sets its sprite,
// ui/common_ranking ranking_card_NN, 502x121); FocusFrame (the player's bracket), CardViewNode,
// CardViewPadding, TopRankGroup (OrderNumText 位), OtherRankGroup (OrderTopNumText～OrderBottomNumText),
// ScoreGroup (ScorePointNumText), FinishFilter (score reached).
// QuestRankingEventRewardListItemView, one reward: CardViewNode, ItemNumText.
// From the equipment sale screen; the plate copies the cached cooking level-reward plate, the text styles
// (67, 22, 37) the cached ranking screen. The client scales each card to the plate's own CardViewNode, so that
// node is card-sized and its layout group lines the items up from the left.
func rankingRewardList(c *clone) Bundle {
	const common = 2 // file id of ui/common
	ranking := c.addExternal("ui/common_ranking.assetbundle")
	root := "QuestRankingEventRewardListPopupMainView"
	plateName, itemName := "QuestRankingEventRewardListPlateView", "QuestRankingEventRewardListItemView"
	c.rename("EquipmentCardSaleListView", root, "")
	c.rect(root, "", R{"size": {1136, 640}})
	c.rect("BackgroundImage", root, R{"size": {740, 590}, "pos": {0, 0}})
	frame := c.find("BackgroundImage", root)
	label := c.find("NumInfoText", root)
	copyOf := func(name string, parent ref, newName string) int64 {
		return c.clone(c.find(name, root), parent, newName, -1)
	}
	empty := func(name string, parent ref, newName string, r R) int64 {
		g := copyOf(name, parent, newName)
		c.clear(g)
		if r != nil {
			c.rect(g, "", r)
		}
		return g
	}
	text := func(parent int64, name, s string, pos, size size, style, font, align int, px, py float64) int64 {
		g := c.textLike(label, parent, name, s, pos, size, align, px, py)
		d := c.text(g, "")
		d["m_FontStylePattern"] = style
		maps.Copy(sub(d, "m_FontData"), M{"m_FontSize": font, "m_MaxSize": font, "m_BestFit": 0})
		return g
	}
	mid := func(parent int64, name, s string, pos, size size, style, font, align int) int64 {
		return text(parent, name, s, pos, size, style, font, align, 0.5, 0.5)
	}
	mid(frame, "TitleText", "報酬一覧", size{0, 262}, size{300, 30}, 6, 26, 4)
	closeBtn := empty("SortButton", frame, "WindowCloseButton", anchored(1, 1, 1, 1, size{5, -7}, size{46, 40}).at(0.5, 0.5))
	c.set(closeBtn, "", "Image", M{"m_Sprite": ppExt(1, 4492642284071778589)}) // global (ui/common gave a white box)

	// Tabs, drawn like the common list tabs.
	var tabs []int64
	for i, t := range [][2]string{{"RankingRewardToggle", "ランキング報酬"}, {"ScoreRewardToggle", "スコア報酬"}} {
		g := copyOf("SortByToggle", frame, t[0])
		c.rect(g, "", anchored(0.5, 0.5, 0.5, 0.5, size{float64(-275 + i*155), 212}, size{150, 40}))
		bg := c.children(g)[0]
		tick := c.children(bg)[0]
		for _, e := range []struct{ g, sprite int64 }{{bg, -970911693005681972}, {tick, -1543323896325813917}} {
			c.rect(e.g, "", R{"size": {150, 40}, "pos": {0, 0}})
			c.set(e.g, "", "Image", M{"m_Sprite": ppExt(common, e.sprite), "m_Type": 1})
		}
		lab := copyOf("SortNameText", g, "TabText")
		c.rect(lab, "", R{"pos": {0, -1}, "size": {130, 20}})
		c.text(lab, "")["m_Text"] = t[1]
		tabs = append(tabs, g)
	}
	// One group, the score tab on in the prefab: the client opens with setOn(ranking, true) then setOn(score,
	// false), and only a change redraws a tab, so the group must switch the score tab off.
	c.addToggleGroup(frame, tabs, tabs[1])

	// The player's own order or score: a dark box with a white label.
	for _, t := range [][3]string{{"SelfRankingOrderGroup", "あなたの順位", "SelfOrderNumText"},
		{"SelfScoreGroup", "あなたのスコア", "SelfScoreNumText"}} {
		g := copyOf("NumBackgroundImage", frame, t[0])
		c.rect(g, "", centre(size{195, 212}, size{300, 34}))
		kids := c.children(g)
		info, value := kids[0], kids[1]
		c.text(info, "")["m_Text"] = t[1]
		c.rect(info, "", R{"pos": {-70, 0}, "size": {140, 18}})
		c.clear(value)
		c.rename(value, t[2], "")
		c.rect(value, "", R{"pos": {70, 0}, "size": {140, 22}})
		d := c.text(value, "")
		d["m_Text"] = ""
		maps.Copy(sub(d, "m_FontData"), M{"m_FontSize": 20, "m_Alignment": 5})
	}
	c.rename("CardScrollView", "ScrollView", root)
	const top, bottom = 112.0, 8.0 // the tabs end 103 px below the frame's top
	c.rect("ScrollView", root, R{"pos": {0, (bottom - top) / 2}, "size": {-6, -(top + bottom)}})
	c.set("ContentViewNode", root, "GridLayoutGroup", grid(padding(97, 0, 10, 10), 502, 121, 0, 10, 1))

	// The plate: a root of its own, made from a plain node.
	top0 := c.find(root, "")
	plate := empty("FilterIconLayout", top0, plateName, nil)
	c.makeRoot(plate, top0)
	c.rect(plate, "", centre(size{}, size{502, 121}))
	image := func(name string, sprite int64, r R) int64 {
		g := empty("NumBackgroundImage", plate, name, r)
		c.set(g, "", "Image", M{"m_Sprite": ppExt(ranking, sprite), "m_RaycastTarget": 0, "m_Type": 0})
		return g
	}
	const card0, focusSprite = 5576147472171730580, -1144795876580658870
	image("BackgroundImage", card0, fill(size{}))
	c.set(image("FocusFrame", focusSprite, centre(size{}, size{524, 143})), "", "Image", M{"m_Type": 1})
	group := func(name string) int64 {
		return empty("FilterIconLayout", plate, name, anchored(0, 0.5, 0, 0.5, size{70, 0}, size{130, 100}).at(0.5, 0.5))
	}
	g := group("TopRankGroup")
	mid(g, "OrderNumText", "1", size{-12, 4}, size{90, 56}, 67, 52, 5)
	mid(g, "OrderFixedText", "位", size{46, -6}, size{30, 24}, 67, 21, 4)
	g = group("OtherRankGroup")
	mid(g, "OrderTopNumText", "11", size{0, 24}, size{130, 30}, 67, 26, 4)
	mid(g, "WaveFixedText", "～", size{0, 2}, size{130, 20}, 67, 18, 4)
	mid(g, "OrderBottomNumText", "50", size{-8, -22}, size{100, 30}, 67, 26, 4)
	mid(g, "BottomFixedText", "位", size{50, -26}, size{30, 22}, 67, 18, 4)
	g = group("ScoreGroup")
	mid(g, "ScorePointNumText", "0", size{0, 8}, size{130, 30}, 67, 24, 4)
	mid(g, "PtFixedText", "Pt", size{0, -22}, size{60, 22}, 67, 18, 4)
	const card = 78
	row := func(name string, parent int64, align int, spacing float64, controlWidth int, r R) int64 {
		g := empty("HeadButtonGroup", parent, name, nil)
		c.set(g, "", "HorizontalLayoutGroup", M{"m_Spacing": spacing, "m_ChildAlignment": align, "m_ChildControlWidth": controlWidth,
			"m_ChildControlHeight": 0, "m_ChildForceExpandWidth": 0, "m_ChildForceExpandHeight": 0, "m_Padding": padding(0, 0, 0, 0)})
		c.set(g, "", "ContentSizeFitter", M{"m_HorizontalFit": 0, "m_VerticalFit": 0}) // keep the size set here
		c.rect(g, "", r)
		return g
	}
	row("CardViewNode", plate, 3, 6, 0, anchored(0, 0.5, 0, 0.5, size{140, 0}, size{card, card}).at(0, 0.5)) // middle left
	empty("FilterIconLayout", plate, "CardViewPadding", anchored(0, 0.5, 0, 0.5, size{136, 0}, size{4, card}).at(0, 0.5))
	done := image("FinishFilter", card0, fill(size{}))
	c.set(done, "", "Image", M{"m_Color": rgba(0, 0, 0, 0.5)})
	g = text(done, "FinishFixedText", "達成済み", size{-12, -5}, size{120, 22}, 22, 18, 5, 1, 1)
	c.rect(g, "", R{"min": {1, 1}, "max": {1, 1}})

	// The item: a card with "×N" at its bottom right, as on the cooking plate.
	item := empty("FilterIconLayout", top0, itemName, nil)
	c.makeRoot(item, top0)
	c.rect(item, "", centre(size{}, size{card, card}))
	empty("FilterIconLayout", item, "CardViewNode", centre(size{}, size{card, card}))
	count := row("RewardNumGroup", item, 5, -1, 1, anchored(1, 0, 1, 0, size{-3, 11}, size{card, 20}).at(1, 0.5)) // middle right
	for _, e := range []struct {
		name, text string
		font       int
	}{{"FixedText", "×", 15}, {"ItemNumText", "1", 17}} {
		g := mid(count, e.name, e.text, size{}, size{0, 20}, 37, e.font, 5)
		c.rect(g, "", R{"min": {0, 0}, "max": {0, 0}})
	}
	c.remove(root, "FixedShadowTopImage", "HeadButtonGroup", "FilterIconLayout", "NumBackgroundImage", "DescriptionText")
	const base = "ui/quest/event/ranking/popup/reward_list"
	return c.save(base+".assetbundle", c.prefab(base+"/questrankingeventrewardlistpopupmainview.prefab", root),
		c.prefab(base+"/questrankingeventrewardlistplateview.prefab", plateName),
		c.prefab(base+"/questrankingeventrewardlistitemview.prefab", itemName))
}

// exShop is ui/shop/ex_shop, ShopExShopMainView: ScrollView, ContentViewNode, ShopExchangesBuyConfirmGroup,
// ShopExchangesBuyConfirmPlateViewNode, ShopTopButton, ShopExchangesBuyConfirmNonTapFilter, ExchangeItemTabNode,
// StoneRecoveryButtonViewNode. Client v1.23.0 never opens it (notes/protocol.md, Shop); it is ready for when
// something does. From the limited-exchange shop, without its currency box and end time.
func exShop(c *clone) Bundle {
	root := "ShopExShopMainView"
	c.rename("ShopLimitedExchangesMainView", root, "")
	node := c.clone(c.find("ShopExchangesBuyConfirmPlateViewNode", root), root, "StoneRecoveryButtonViewNode", 1)
	c.rect(node, "", centre(size{0, 160}, size{316, 40}))
	c.remove(root, "PossessionBaseImage", "EndTimeBaseImage")
	return c.save("ui/shop/ex_shop.assetbundle", c.prefab("ui/shop/ex_shop/shopexshopmainview.prefab", root))
}

// ---------------------------------------------------------------------------- account transfer

// The two transfer bundles come from global, which holds the popup frame (PopupBaseView: window, CloseButton,
// ButtonNode), the message text (PopupBaseMessageView), the popup button (PopupBaseButtonView) and their art;
// externalize keeps that art in global. Texts the client never sets are written here.

func (c *clone) openGlobal() {
	c.frame = "PopupBaseView"
	c.msg = c.find("MessageText", "PopupBaseMessageView")
	if c.kind(infoBox) != "Sprite" {
		failf("global has no popup_info_box")
	}
}

var textGrey = [4]float64{0.298, 0.298, 0.298, 1}

type label struct {
	name, text string
	pos, size  size
	font       int
	align      int     // 0: centred
	left       bool    // pos is the left end
	right      bool    // pos is the right end
	alpha      float64 // 0: opaque
}

func (c *clone) label(parent int64, l label) int64 {
	px, align := 0.5, 4
	if l.left {
		px, align = 0, 3
	}
	if l.right {
		px, align = 1, 5
	}
	if l.font == 0 {
		l.font = 22
	}
	if l.alpha == 0 {
		l.alpha = 1
	}
	g := c.textLike(c.msg, parent, l.name, l.text, l.pos, l.size, align, px, 0.5)
	d := c.text(g, "")
	d["m_Color"] = rgba(textGrey[0], textGrey[1], textGrey[2], l.alpha)
	maps.Copy(sub(d, "m_FontData"), M{"m_FontSize": l.font, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 1, "m_LineSpacing": 1})
	return g
}

// emptyNode is a see-through copy of the popup frame's line.
func (c *clone) emptyNode(parent int64, name string) int64 {
	g := c.clone(c.find("FixedLineImage", c.frame), parent, name, -1)
	c.set(g, "", "Image", M{"m_Color": rgba(1, 1, 1, 0), "m_Sprite": pp(0), "m_RaycastTarget": 0})
	return g
}

// group is an empty node that its parent's layout group makes w x h.
func (c *clone) group(parent int64, w, h float64) int64 {
	g := c.emptyNode(parent, "ContentGroup")
	c.set(g, "", "LayoutElement", M{"m_IgnoreLayout": 0, "m_MinWidth": w, "m_MinHeight": h, "m_PreferredWidth": w, "m_PreferredHeight": h})
	return g
}

// inputBox is an input field on the info box sprite, for letters and digits (the client's rule for transfer
// passwords, and the server's codes).
func (c *clone) inputBox(parent int64, name string, pos, sz size, placeholder string, limit, font int) M {
	box := c.clone(c.find("FixedLineImage", c.frame), parent, name, -1)
	c.set(box, "", "Image", M{"m_Sprite": pp(infoBox), "m_Type": 1, "m_RaycastTarget": 1})
	c.rect(box, "", centre(pos, sz))
	text := c.label(box, label{name: "Text", font: font})
	ph := c.label(box, label{name: "Placeholder", text: placeholder, font: font - 4, alpha: 0.5})
	for _, g := range []int64{text, ph} {
		c.rect(g, "", fill(size{-24, -8}))
		maps.Copy(sub(c.text(g, ""), "m_FontData"), M{"m_RichText": 0, "m_VerticalOverflow": 0})
	}
	f := c.addInputField(box, text, ph, limit, 0)
	f["m_CharacterValidation"] = 3
	return f
}

func (c *clone) passwordBox(parent int64, name string, y float64, placeholder string) {
	maps.Copy(c.inputBox(parent, name, size{0, y}, size{520, 56}, placeholder, 20, 24), M{"m_ContentType": 7, "m_InputType": 2})
}

// passingCode is ui/passing_code (header menu, transfer code), two popup contents:
// PassingCodePasswordPopupContentView (PasswordInputField, PasswordConfirmInputField: the client checks that
// they match and are 4-20 letters or digits) and PassingCodeIssuePopupContentView (CodeInputField shows the
// issued code; CopyButton copies it).
func passingCode(c *clone) Bundle {
	c.openGlobal()
	pw, issue := "PassingCodePasswordPopupContentView", "PassingCodeIssuePopupContentView"
	c.cloneRoot("PopupBaseMessageView", issue)
	c.rename("PopupBaseMessageView", pw, "")
	const w = 588
	g := c.group(c.find(pw, ""), w, 300)
	c.label(g, label{name: "FixedMessageText", text: "引き継ぎ用のパスワードを設定してください。\n（半角英数字 4〜20 文字）", pos: size{0, 112}, size: size{w, 64}})
	c.label(g, label{name: "FixedPasswordText", text: "パスワード", pos: size{-260, 56}, size: size{300, 30}, font: 20, left: true})
	c.passwordBox(g, "PasswordInputField", 18, "パスワード")
	c.label(g, label{name: "FixedPasswordConfirmText", text: "パスワード（確認）", pos: size{-260, -44}, size: size{300, 30}, font: 20, left: true})
	c.passwordBox(g, "PasswordConfirmInputField", -82, "もう一度入力")

	g = c.group(c.find(issue, ""), w, 260)
	c.label(g, label{name: "FixedMessageText", text: "引き継ぎコードを発行しました。\n新しい端末では、タイトル画面の引き継ぎから\nこのコードとパスワードを入力してください。",
		pos: size{0, 82}, size: size{w, 96}, font: 20})
	maps.Copy(c.inputBox(g, "CodeInputField", size{-90, -10}, size{380, 64}, "", 0, 30), M{"m_CharacterValidation": 0, "m_ReadOnly": 1})
	btn := c.clone(c.find("UIButton", "PopupBaseButtonView"), g, "CopyButton", -1)
	c.rect(btn, "", R{"min": {0.5, 0.5}, "max": {0.5, 0.5}, "pos": {196, -10}, "pivot": {0.5, 0.5}})
	c.text(c.findIn("ButtonText", btn), "")["m_Text"] = "コピー"
	c.label(g, label{name: "FixedNoteText", text: "コードを発行し直すと、前のコードは使えなくなります。", pos: size{0, -90}, size: size{w, 30}, font: 18})
	c.remove(pw, "MessageText")
	c.remove(issue, "MessageText")
	c.externalize(pw, issue)
	return c.save("ui/passing_code.assetbundle", c.prefab("ui/passing_code/passingcodepasswordpopupcontentview.prefab", pw),
		c.prefab("ui/passing_code/passingcodeissuepopupcontentview.prefab", issue))
}

// findIn looks a GameObject up by name inside g.
func (c *clone) findIn(name string, g int64) int64 {
	for _, p := range c.subtree(g) {
		if c.t(p)["m_Name"] == name {
			return p
		}
	}
	failf("%s: no %s in the copy", c.src, name)
	return 0
}

// titleTransfer is ui/title/transfer (title screen, transfer button). TitleInputTransferCodePopupContentView, a
// whole popup: button CloseButton; ButtonNode (cancel and OK are added there); inputs TransferCodeInputField,
// PasswordInputField. TitleConfirmTransferAccountPopupContentView, a popup content: texts UserNameText,
// UserTitleNameText, LevelText, UnitPossessionText; UIUserIconViewNode gets the icon.
func titleTransfer(c *clone) Bundle {
	c.openGlobal()
	win, conf := "TitleInputTransferCodePopupContentView", "TitleConfirmTransferAccountPopupContentView"
	c.rename("PopupBaseView", win, "")
	c.frame = win
	c.rename("PopupBaseMessageView", conf, "")
	const w = 588
	g := c.group(c.find("ContentNode", win), w, 330)
	c.label(g, label{name: "FixedTitleText", text: "データ引き継ぎ", pos: size{0, 140}, size: size{w, 40}, font: 30})
	c.label(g, label{name: "FixedMessageText", text: "引き継ぎコードとパスワードを入力してください。", pos: size{0, 98}, size: size{w, 30}, font: 20})
	c.label(g, label{name: "FixedTransferCodeText", text: "引き継ぎコード", pos: size{-260, 56}, size: size{300, 30}, font: 20, left: true})
	c.inputBox(g, "TransferCodeInputField", size{0, 18}, size{520, 56}, "英数字 12 文字", 12, 24)
	c.label(g, label{name: "FixedPasswordText", text: "パスワード", pos: size{-260, -44}, size: size{300, 30}, font: 20, left: true})
	c.passwordBox(g, "PasswordInputField", -82, "パスワード")

	g = c.group(c.find(conf, ""), w, 250)
	c.label(g, label{name: "FixedMessageText", text: "このアカウントを引き継ぎます。よろしいですか？", pos: size{0, 100}, size: size{w, 30}, font: 20})
	c.rect(c.emptyNode(g, "UIUserIconViewNode"), "", centre(size{-200, -15}, size{120, 120}))
	for _, l := range []label{
		{name: "UserNameText", pos: size{-120, 42}, size: size{380, 34}, font: 26, left: true},
		{name: "UserTitleNameText", pos: size{-120, 8}, size: size{380, 28}, font: 20, left: true},
		{name: "FixedLevelText", text: "ランク", pos: size{-120, -32}, size: size{200, 28}, font: 20, left: true},
		{name: "LevelText", pos: size{260, -32}, size: size{160, 28}, right: true},
		{name: "FixedUnitPossessionText", text: "所持ユニット数", pos: size{-120, -66}, size: size{200, 28}, font: 20, left: true},
		{name: "UnitPossessionText", pos: size{260, -66}, size: size{160, 28}, right: true},
	} {
		c.label(g, l)
	}
	c.remove(conf, "MessageText")
	c.externalize(win, conf)
	return c.save("ui/title/transfer.assetbundle", c.prefab("ui/title/transfer/titleinputtransfercodepopupcontentview.prefab", win),
		c.prefab("ui/title/transfer/titleconfirmtransferaccountpopupcontentview.prefab", conf))
}

// ---------------------------------------------------------------------------- help

// helpList is ui/help, three prefabs and two sprites. HelpListMainView: text TitleText (the topic's title);
// ContentViewNode (one plate per category) and WebViewNode (a native web view of its size shows the topic).
// HelpListPlateView: button PlateButton (opens the topic list; its image is help_list_button_01 closed, _02
// open), text TitleText, HelpListSubPlateViewNode (the topics; the client never hides it at first, so the
// prefab does). HelpListSubPlateView: button SubPlateButton, text TitleText. From the information list, which
// becomes a left column. Plates grow with their topics: layout groups all the way down, and a
// ContentSizeFitter on the list.
func helpList(c *clone) Bundle {
	main, plate, topic := "HelpListMainView", "HelpListPlateView", "HelpListSubPlateView"
	// ui/common: list_button_base (white frame, 33x44, sliced) and the same in blue.
	closed := c.importObject("ui/common.assetbundle", -4153541050712273086, M{"m_Name": "help_list_button_01"})
	opened := c.importObject("ui/common.assetbundle", 4688874680974606170, M{"m_Name": "help_list_button_02"})
	column := c.comp(c.find("ContentViewNode", "InformationMainView"), "VerticalLayoutGroup")
	element := c.comp(c.find("InformationPopupContentView", ""), "LayoutElement")
	empty := c.find("PagerButtonViewNode", "PastInformationMainView") // a RectTransform only
	stack := func(pad M, spacing float64) M {
		return M{"m_ChildAlignment": 0, "m_ChildForceExpandWidth": 1, "m_ChildForceExpandHeight": 0,
			"m_ChildControlWidth": 1, "m_ChildControlHeight": 1, "m_Padding": pad, "m_Spacing": spacing}
	}
	height := func(g int64, h float64) {
		c.addCopy(g, element, M{"m_MinWidth": -1, "m_MinHeight": h, "m_PreferredHeight": h})
	}
	plateLike := func(root, button string, h float64, font int, arrow size, sprite int64) {
		c.remove(root, "NewIconImage", "OpenTimeText")
		c.rename("PlateButton", button, root)
		if sprite != 0 {
			c.set(button, root, "Image", M{"m_Sprite": pp(sprite), "m_Type": 1})
		}
		c.rect(button, root, anchored(0, 0, 1, 1, size{}, size{}))
		c.rect("ArrowImage", root, anchored(1, 0.5, 1, 0.5, size{-22, 0}, arrow))
		c.rect("TitleText", root, anchored(0, 0, 1, 1, size{-10, 0}, size{-60, 0}))
		maps.Copy(sub(c.text("TitleText", root), "m_FontData"),
			M{"m_FontSize": font, "m_Alignment": 3, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 0})
		c.rect(root, "", R{"size": {300, h}})
	}

	// Topic row: a second copy of the information plate.
	c.cloneRoot("InformationPlateView", topic)
	plateLike(topic, "SubPlateButton", 50, 20, size{12, 21}, 0)
	height(c.find(topic, ""), 50)
	// The client keeps no "current topic"; Unity's Selected state (from a press to the next press elsewhere) is
	// the only highlight a bundle can give. Gold, instead of the template's barely visible grey.
	sub(c.edit(c.comp(c.find("SubPlateButton", topic), "UIButton")), "m_Colors")["m_SelectedColor"] = rgba(1, 0.8, 0.42, 1)

	// Category plate: the button, then its topics.
	c.rename("InformationPlateView", plate, "")
	plateLike(plate, "PlateButton", 52, 22, size{14, 25}, closed)
	height(c.find("PlateButton", plate), 52)
	c.addCopy(c.find(plate, ""), column, stack(padding(0, 0, 0, 0), 4))
	node := c.clone(empty, plate, "HelpListSubPlateViewNode", -1)
	c.addCopy(node, column, stack(padding(18, 0, 0, 6), 4))
	c.edit(node)["m_IsActive"] = 0

	// Main view: the list on the left, title and web page on the right.
	c.rename("InformationMainView", main, "")
	c.remove(main, "FixedImage")
	bg := c.find("BackgroundImage", main)
	const listW = 340.0
	c.rect("ScrollView", main, anchored(0, 0, 0, 1, size{3, 0}, size{listW, -6}).at(0, 0.5))
	c.rect("Viewport", main, R{"pos": {6, -10}, "size": {-30, -20}})
	c.rect("Scrollbar", main, R{"pos": {-8, -10}, "size": {6, -20}})
	content := c.find("ContentViewNode", main)
	c.set(content, "", "VerticalLayoutGroup", stack(padding(6, 6, 8, 8), 6))
	c.addBuiltin(content, "ContentSizeFitter", "UnityEngine.UI", "UnityEngine.UI.dll",
		M{"m_HorizontalFit": 0, "m_VerticalFit": 2}, "m_HorizontalFit", "m_VerticalFit") // 2: PreferredSize
	const rightX = (3+listW+12+1020-12)/2 - 510 // the centre of the space right of the list
	const rightW = 1020 - 12 - (3 + listW + 12)
	src := c.find("TitleText", topic)
	t := c.textLike(src, bg, "TitleText", "ヘルプ", size{rightX, 232}, size{rightW, 40}, 4, 0.5, 0.5)
	maps.Copy(sub(c.text(t, ""), "m_FontData"), M{"m_FontSize": 26, "m_HorizontalOverflow": 0})
	hint := c.textLike(src, bg, "FixedHintText", "左の一覧から項目を選んでください。", size{rightX, -10}, size{rightW, 40}, 4, 0.5, 0.5)
	sub(c.text(hint, ""), "m_FontData")["m_FontSize"] = 22
	web := c.clone(empty, bg, "WebViewNode", -1)
	c.rect(web, "", centre(size{rightX, -24}, size{rightW, 446}))
	return c.save("ui/help.assetbundle", c.prefab("ui/help/helplistmainview.prefab", main),
		c.prefab("ui/help/helplistplateview.prefab", plate), c.prefab("ui/help/helplistsubplateview.prefab", topic),
		asset{"ui/help/help_list_button_01.png", []int64{closed}}, asset{"ui/help/help_list_button_02.png", []int64{opened}})
}
