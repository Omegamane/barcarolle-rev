package prepare

import (
	"encoding/binary"
	"fmt"
	"slices"
)

// The prologue's two training battles (TutorialStep 200 and 400) play guide adventures 1-6 and show masks 0-2
// (masks.go); none was ever cached and the original text is lost. These are stand-ins: 一姫 runs the training
// simulation. When the client shows what:
//
//	200 guide 1 | 201 mask 0, wait for enemy group 1 | 202 guide 2 | 203 mask 0, group 1 defeated
//	204 mask 0, group 2 arrives | 205 mask 1, use unit 37's skill (slot 1) | 206 mask 0, battle clear
//	207 guide 3 | 208 mask 0, battle end
//	400 mask 0, the boss appears | 401 guide 4 | 402 mask 0, its special attack ends | 403 guide 5
//	404 mask 2, use the commander burst | 405 mask 0, battle clear | 406 guide 6 | 407 mask 0

type guide struct {
	synopsis string
	lines    [][2]string // speaker, text; $n is a line break
}

const ichihime, yuuji = "一姫", "雄二"

var guides = []guide{
	{"戦闘訓練フェイズ１の説明。", [][2]string{
		{ichihime, "ログイン完了。ここは訓練用の仮想空間よ。"},
		{ichihime, "スピアーズのユニットは、敵を見つけると$n自分の判断で攻撃するわ。"},
		{yuuji, "俺は指揮に専念すればいいわけか。"},
		{ichihime, "そういうこと。まずは天音の動きを見ていて。"}}},
	{"訓練用エネミーとの戦い方。", [][2]string{
		{ichihime, "訓練用のダミーエネミーが来たわね。"},
		{ichihime, "ユニットは射程に入った敵を自動で攻撃するわ。$nカードの下のゲージがユニットのHPよ。"},
		{ichihime, "左上の残り時間がなくなる前に、$n全ての敵を倒しなさい。"}}},
	{"フェイズ１クリア。スキルの使いどころ。", [][2]string{
		{ichihime, "フェイズ１、クリア。上出来よ。"},
		{ichihime, "スキルは一度使うと、しばらくは$n次が使えないわ。使いどころを見極めてね。"},
		{yuuji, "了解だ。"}}},
	{"フェイズ２、大型エネミーの出現。", [][2]string{
		{ichihime, "フェイズ２の相手は大型の訓練用兵器、$n『Ar-Dra T』よ。"},
		{ichihime, "大型の敵は強力な攻撃を仕掛けてくるわ。$n気を抜かないで。"}}},
	{"コマンダーバーストの説明。", [][2]string{
		{ichihime, "なかなかの一撃ね……。$nユージ、ここはあなたの出番よ。"},
		{ichihime, "バーストは、指揮官のあなただけが使える切り札。$nゲージは満タンにしておいたわ。"},
		{ichihime, "右下のボタンをタップして発動しなさい。"},
		{yuuji, "わかった、やってみる。"}}},
	{"戦闘訓練の全フェイズ終了。", [][2]string{
		{ichihime, "戦闘訓練、全フェイズ終了。お疲れ様。"},
		{ichihime, "ユニットのスキルとバースト、$nこの二つが戦いの要よ。忘れないでね。"}}},
}

// Instruction numbers of the game's adventure scripts (AdvUserInstructionNo + 30, except END).
const (
	opEnd           = 21
	opReadMessage   = 31
	opWaitWork      = 32
	opOpenEpisode   = 33
	opCloseEpisode  = 34
	opCharaDelete   = 35
	opCharaRegister = 36
	opDispExecution = 40
	opCharaOut      = 41
	opMessageWindow = 57
	opTalkBright    = 60
)

// script writes a compiled adventure script (EVSC4.00): a header, 8-byte commands (an instruction is followed
// by its arguments, ints or strings), and the strings, each its own copy.
type script struct{ words, strings []byte }

func (s *script) word(kind byte, v uint32) {
	s.words = binary.LittleEndian.AppendUint32(append(s.words, kind, 0xFF, 0xFF, 0xFF), v)
}

func (s *script) op(no int, args ...any) {
	s.word(0, uint32(no|len(args)<<16))
	for _, a := range args {
		switch x := a.(type) {
		case int:
			s.word(1, uint32(x))
		case string:
			s.word(3, uint32(len(s.strings)))
			s.strings = append(append(s.strings, x...), 0)
			for len(s.strings)%4 != 0 {
				s.strings = append(s.strings, 0)
			}
		}
	}
}

func (s *script) bytes() []byte {
	const head, stack = 0x2C, 2048
	str := head + len(s.words)
	end := str + len(s.strings)
	b := []byte("EVSC4.00")
	for _, v := range []int{head, len(s.words) / 8, str, len(s.strings), end, 0, end, 0, stack} {
		b = binary.LittleEndian.AppendUint32(b, uint32(v))
	}
	return slices.Concat(b, s.words, s.strings)
}

// guideScript has 一姫 (character 48, as in prologue 92) over the battle, a READ_MESSAGE per line.
func guideScript(lines [][2]string) []byte {
	const chara = 48
	s := &script{}
	s.op(opMessageWindow, 0)
	s.op(opOpenEpisode, 10, 0)
	s.op(opCharaRegister, chara, chara, 1, 2, 0, 0)
	s.op(opDispExecution, 1, 10, 1)
	s.op(opMessageWindow, 1)
	for _, l := range lines {
		bright := 0
		if l[0] == ichihime {
			bright = chara
		}
		s.op(opTalkBright, bright, 0, 0)
		s.op(opReadMessage, l[0], l[1], 23, 0, 0)
		s.op(opWaitWork, 7)
	}
	s.op(opMessageWindow, 0)
	s.op(opTalkBright, 0, 0, 0)
	s.op(opCharaOut, chara, 4, 1)
	s.op(opCharaDelete, chara)
	s.op(opWaitWork, 10)
	s.op(opCloseEpisode, 10, 0)
	s.op(opEnd)
	return s.bytes()
}

// textBundle is a bundle with one TextAsset, from a cached one of the same kind.
func (c *clone) textBundle(base, name string, data []byte) Bundle {
	id := c.first("TextAsset")
	t := c.edit(id)
	t["m_Name"], t["m_Script"] = name, string(data)
	return c.save(base+name+".assetbundle", asset{base + name + ".bytes", []int64{id}})
}

func guideAdventure(n int) func(*clone) Bundle {
	return func(c *clone) Bundle {
		return c.textBundle("adventure/eventdata/", fmt.Sprintf("eventdata%07d.evsc", n), guideScript(guides[n-1].lines))
	}
}

// guideSynopsis is the string table the client loads with every script: STRL1.00, the count, an (id, offset
// of the text) per entry, the texts.
func guideSynopsis(n int) func(*clone) Bundle {
	return func(c *clone) Bundle {
		b := []byte("STRL1.00")
		for _, v := range []uint32{1, 0, 20} {
			b = binary.LittleEndian.AppendUint32(b, v)
		}
		b = append(append(b, guides[n-1].synopsis...), 0)
		return c.textBundle("adventure/adv_str_data/", fmt.Sprintf("adv_str_%07d.strd", n), b)
	}
}
