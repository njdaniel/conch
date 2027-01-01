package names

// latinForms are the Latin letters that read as a plain one and that neither
// Unicode's decompositions nor confusables.txt reduce to it: small capitals,
// letters with a stroke or a tail, open, turned and reversed ones. They are
// for the reading of AuthorityWord alone; Keys does not use them.
//
// The list is every such letter by its Unicode name, except the turned w,
// which the tables take for a small capital m. TestLatinFormsAreComplete
// fails when it is not, and prints what is missing.
var latinForms = map[string]string{
	"a": "ȺɐᴀᶏⱥⱯ",
	"b": "ʙᵬᶀꞖꞗ",
	"c": "ƇƈɕↄꜾꜿꞒꞓꞔꟄ𝼝",
	"d": "ȡᴅᵭᶁᶑꝹꝺꟇꟈ𝼥",
	"e": "ƎƐǝɘɛᴇᶒᶓⱸⱻꬴ",
	"f": "ᶂꜰꝻꝼ",
	"g": "ɢʛᵷᵹꝽꞠꞡ𝼂",
	"h": "ɥʜʮʯⱨꞍꞕ",
	"i": "ᴉᶖ𝼚",
	"j": "ʝᴊ",
	"k": "ʞᴋᶄⱪꝁꝂꝃꝄꝅꞢꞣꞰ𝼃𝼐",
	"l": "ȴɬʟᴌᶅⱠⱡꝈꝉꞎꞭꬷꬸꬹ𝼄𝼑𝼓𝼦",
	"m": "ʍɰᴍᶆꬺ",
	"n": "ȵɴᴎᶇꞐꞑꞤꞥꬻ𝼧",
	"o": "ƆɔᴐᴓᶗⱺꝌꝍꬿ𝼛",
	"p": "ᴘᵱᶈꝐꝑꝒꝓꝔꝕ",
	"q": "ɊɋꝖꝗꝘꝙꞯ",
	"r": "ɹɺɻɾɿʀᴙᴚᵳᶉⱹꝚꝛꞂꞃꞦꞧꭆꭉꭨ𝼈𝼕𝼖𝼨",
	"s": "ȿᶊẜⱾꞄꞅꞨꞩꟉꟊ𝼞𝼩",
	"t": "ȶʇʈᴛⱦꞆꞇꞱ𝼉𝼍𝼪",
	"u": "ᴝᶙꞸꞹ",
	"v": "ɅʌⱱⱴꝞꝟ",
	"w": "Ⱳⱳ",
	"x": "ᶍꭖꭗꭘꭙ",
	"y": "ʎ𝼆",
	"z": "ɀʑᶎⱿꟆ",
}
