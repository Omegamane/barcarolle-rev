# Translating the game

The game is in Japanese. The program has an **editor for translators**: it shows the original beside the English, and the text box as the
game will draw it. It starts from a draft of the prologue, chapter 1 and some game terms.

**The draft was made by a machine and checked by nobody.** It is marked that way until a person corrects it or keeps it. The editor itself
has no machine translation: everything else is yours to write.

## Translate

1. Prepare the game files first (choice 1 in the menu; see the [README](../README.md)).
2. Choose **7** in the menu, or run `barcarolle translate`. The editor opens in your browser, at `http://127.0.0.1:8090/`. Only your computer
   can open it.
3. Pick a story on the left and write. It saves as you type. Ctrl+Enter goes to the next open text. On a draft, "It's right, keep it" makes
   it yours. The editor says when a text is too long for its box or uses a letter the game's font lacks.

Your texts are in `my-translation/en`, as plain text files. Keep a copy of that folder.

## See it in the game

1. Choose **Build for the game** in the editor.
2. Stop the editor, then choose **6** in the menu and answer yes when it asks about the translation, or run `barcarolle serve -translated`.
3. Start the game again.

Texts nobody has translated yet stay in Japanese.

**Switch the language in the game:** open the menu, then ヘルプ (help). The first topic, **言語 / Language**, has a page with two buttons. Close
the game completely and start it again: the language changes at the next start. The server remembers the choice, and it applies to
everyone who plays on that server. The topic is only there while the server runs with a translation.

Without the translation, the next start of the server brings the Japanese back. Your account isn't touched.

**On a phone with the server inside the app:** build the translation first, then make the app again with choice 2 in the menu and answer yes when
it asks about the translation (or `barcarolle patch -standalone -translation DIR`, with the folder that holds the built files, `translated/en` in the
data folder). Install it over the old app: your account stays. After you change the translation, build it and make the app again.

## Work together

**Export mine** makes a zip with the texts you wrote or kept, without the untouched drafts. It holds nothing of the game, so you can share
it. **Add someone's translation** takes such a zip in and asks you about each text where you both wrote something different.

Don't share the files that "Build for the game" makes, or screenshots of the editor: they contain the game's own text and art.

[Back to the README](../README.md)
