package demo

import (
	"archive/zip"
	"bytes"
	"fmt"
	"html"
	"image/color"

	"github.com/fogleman/gg"
	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

var shelves = []string{"Classics", "Adventure", "Strange Tales", "Philosophy", "Nature & Essays"}

// title is a public-domain work; shelf indexes shelves, opening is its first line.
type title struct {
	Title, Author string
	Shelf         int
	Opening       string
}

var library = []title{
	{"Pride and Prejudice", "Jane Austen", 0, "It is a truth universally acknowledged, that a single man in possession of a good fortune, must be in want of a wife."},
	{"Moby-Dick", "Herman Melville", 1, "Call me Ishmael."},
	{"Frankenstein", "Mary Shelley", 2, "You will rejoice to hear that no disaster has accompanied the commencement of an enterprise which you have regarded with such evil forebodings."},
	{"Meditations", "Marcus Aurelius", 3, "Of my grandfather Verus I have learned to be gentle and meek, and to refrain from all anger and passion."},
	{"Walden", "Henry David Thoreau", 4, "When I wrote the following pages, or rather the bulk of them, I lived alone, in the woods, a mile from any neighbor."},
	{"A Tale of Two Cities", "Charles Dickens", 0, "It was the best of times, it was the worst of times."},
	{"The Odyssey", "Homer", 1, "Tell me, O Muse, of that ingenious hero who travelled far and wide after he had sacked the famous town of Troy."},
	{"The Metamorphosis", "Franz Kafka", 2, "As Gregor Samsa awoke one morning from uneasy dreams he found himself transformed in his bed into a gigantic insect."},
	{"The Republic", "Plato", 3, "I went down yesterday to the Piraeus with Glaucon the son of Ariston."},
	{"On the Origin of Species", "Charles Darwin", 4, "When on board H.M.S. Beagle, as naturalist, I was much struck with certain facts in the distribution of the inhabitants of South America."},
	{"Anna Karenina", "Leo Tolstoy", 0, "Happy families are all alike; every unhappy family is unhappy in its own way."},
	{"Treasure Island", "Robert Louis Stevenson", 1, "Squire Trelawney, Dr. Livesey, and the rest of these gentlemen having asked me to write down the whole particulars about Treasure Island."},
	{"Dracula", "Bram Stoker", 2, "Left Munich at 8:35 P.M., on 1st May, arriving at Vienna early next morning."},
	{"The Art of War", "Sun Tzu", 3, "Sun Tzu said: The art of war is of vital importance to the State."},
	{"Leaves of Grass", "Walt Whitman", 4, "One's-Self I sing, a simple separate person, yet utter the word Democratic, the word En-Masse."},
	{"Jane Eyre", "Charlotte Brontë", 0, "There was no possibility of taking a walk that day."},
	{"Twenty Thousand Leagues Under the Sea", "Jules Verne", 1, "The year 1866 was signalised by a remarkable incident, a mysterious and puzzling phenomenon, which doubtless no one has yet forgotten."},
	{"Wuthering Heights", "Emily Brontë", 2, "I have just returned from a visit to my landlord, the solitary neighbour that I shall be troubled with."},
	{"The Prince", "Niccolò Machiavelli", 3, "All states, all powers, that have held and hold rule over men have been and are either republics or principalities."},
	{"Essays, First Series", "Ralph Waldo Emerson", 4, "Trust thyself: every heart vibrates to that iron string."},
	{"Middlemarch", "George Eliot", 0, "Who that cares much to know the history of man, and how the mysterious mixture behaves under the varying experiments of Time, has not dwelt, at least briefly, on the life of Saint Theresa?"},
	{"Around the World in Eighty Days", "Jules Verne", 1, "Mr. Phileas Fogg lived, in 1872, at No. 7, Saville Row, Burlington Gardens."},
	{"The Picture of Dorian Gray", "Oscar Wilde", 2, "The studio was filled with the rich odour of roses."},
	{"Thus Spake Zarathustra", "Friedrich Nietzsche", 3, "When Zarathustra was thirty years old, he left his home and the lake of his home, and went into the mountains."},
	{"Little Women", "Louisa May Alcott", 0, "Christmas won't be Christmas without any presents, grumbled Jo, lying on the rug."},
	{"The Call of the Wild", "Jack London", 1, "Buck did not read the newspapers, or he would have known that trouble was brewing."},
	{"The Time Machine", "H. G. Wells", 2, "The Time Traveller (for so it will be convenient to speak of him) was expounding a recondite matter to us."},
	{"Great Expectations", "Charles Dickens", 0, "My father's family name being Pirrip, and my Christian name Philip, my infant tongue could make of both names nothing longer or more explicit than Pip."},
	{"Heart of Darkness", "Joseph Conrad", 1, "The Nellie, a cruising yawl, swung to her anchor without a flutter of the sails, and was at rest."},
	{"The War of the Worlds", "H. G. Wells", 2, "No one would have believed in the last years of the nineteenth century that this world was being watched keenly and closely by intelligences greater than man's."},
	{"Crime and Punishment", "Fyodor Dostoevsky", 0, "On an exceptionally hot evening early in July a young man came out of the garret in which he lodged and walked slowly, as though in hesitation, towards the bridge."},
	{"Adventures of Huckleberry Finn", "Mark Twain", 1, "You don't know about me without you have read a book by the name of The Adventures of Tom Sawyer; but that ain't no matter."},
	{"The Adventures of Sherlock Holmes", "Arthur Conan Doyle", 2, "To Sherlock Holmes she is always the woman."},
	{"Emma", "Jane Austen", 0, "Emma Woodhouse, handsome, clever, and rich, with a comfortable home and happy disposition, seemed to unite some of the best blessings of existence."},
	{"The Wonderful Wizard of Oz", "L. Frank Baum", 1, "Dorothy lived in the midst of the great Kansas prairies, with Uncle Henry, who was a farmer, and Aunt Em, who was the farmer's wife."},
	{"The Scarlet Letter", "Nathaniel Hawthorne", 0, "A throng of bearded men, in sad-coloured garments and grey steeple-crowned hats, was assembled in front of a wooden edifice."},
	{"Alice's Adventures in Wonderland", "Lewis Carroll", 1, "Alice was beginning to get very tired of sitting by her sister on the bank, and of having nothing to do."},
	{"Persuasion", "Jane Austen", 0, "Sir Walter Elliot, of Kellynch Hall, in Somersetshire, was a man who, for his own amusement, never took up any book but the Baronetage."},
}

var notebooks = []struct {
	Title string
	Pages int
}{{"Meeting notes", 6}, {"Reading journal", 8}, {"Sketches", 4}, {"Garden plans", 3}, {"Lecture: Thermodynamics", 7}, {"Ideas", 5}}

var (
	boldFont, _    = truetype.Parse(gobold.TTF)
	regularFont, _ = truetype.Parse(goregular.TTF)
	coverColors    = []color.RGBA{{0x2f, 0x3e, 0x46, 255}, {0x6b, 0x3e, 0x2e, 255}, {0x3d, 0x5a, 0x45, 255}, {0x4a, 0x3b, 0x5c, 255}, {0x8a, 0x6d, 0x3b, 255}}
)

// cover draws a plain typographic cover, coloured by shelf.
func cover(t title) ([]byte, error) {
	dc := gg.NewContext(600, 900)
	dc.SetColor(coverColors[t.Shelf%len(coverColors)])
	dc.Clear()
	dc.SetRGB(0.96, 0.94, 0.89)
	dc.SetLineWidth(3)
	dc.DrawRectangle(36, 36, 528, 828)
	dc.Stroke()
	dc.SetFontFace(truetype.NewFace(boldFont, &truetype.Options{Size: 54}))
	dc.DrawStringWrapped(t.Title, 300, 340, 0.5, 0.5, 460, 1.25, gg.AlignCenter)
	dc.SetFontFace(truetype.NewFace(regularFont, &truetype.Options{Size: 30}))
	dc.DrawStringWrapped(t.Author, 300, 720, 0.5, 0.5, 460, 1.3, gg.AlignCenter)
	var out bytes.Buffer
	err := dc.EncodePNG(&out)
	return out.Bytes(), err
}

// epub builds a minimal valid EPUB 3: the stored mimetype first, the
// container, the package document, navigation, one text file and the cover.
func epub(id string, t title, coverPNG []byte) ([]byte, error) {
	e := html.EscapeString
	files := []struct{ name, body string }{
		{"META-INF/container.xml", `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`},
		{"OEBPS/content.opf", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="id">urn:uuid:%s</dc:identifier><dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:language>en</dc:language>
<meta property="dcterms:modified">2026-01-01T00:00:00Z</meta><meta name="cover" content="cover"/>
</metadata>
<manifest>
<item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="text" href="text.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="text"/></spine>
</package>`, id, e(t.Title), e(t.Author))},
		{"OEBPS/nav.xhtml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>%[1]s</title></head>
<body><nav epub:type="toc"><ol><li><a href="text.xhtml">%[1]s</a></li></ol></nav></body></html>`, e(t.Title))},
		{"OEBPS/text.xhtml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>%s</title></head>
<body><h1>%s</h1><p>%s</p><p>%s</p></body></html>`, e(t.Title), e(t.Title), e(t.Author), e(t.Opening))},
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err == nil {
		_, err = w.Write([]byte("application/epub+zip"))
	}
	for _, f := range files {
		if err == nil {
			w, err = z.Create(f.name)
		}
		if err == nil {
			_, err = w.Write([]byte(f.body))
		}
	}
	if err == nil {
		w, err = z.CreateHeader(&zip.FileHeader{Name: "OEBPS/cover.png", Method: zip.Store})
	}
	if err == nil {
		_, err = w.Write(coverPNG)
	}
	if err == nil {
		err = z.Close()
	}
	return out.Bytes(), err
}
