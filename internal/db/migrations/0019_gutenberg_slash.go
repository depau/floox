package migrations

func init() { Migrations.MustRegister(execSQL(gutenbergSlashUp), execSQL("")) }

// Settings dropped the trailing slash of OPDS URLs, without which gutenberg.org
// answers 404.
const gutenbergSlashUp = `
UPDATE catalogues SET url = url || '/' WHERE url IN (
 'https://www.gutenberg.org/ebooks.opds', 'https://gutenberg.org/ebooks.opds',
 'http://www.gutenberg.org/ebooks.opds', 'http://gutenberg.org/ebooks.opds',
 'https://www.gutenberg.org/ebooks/search.opds', 'https://gutenberg.org/ebooks/search.opds',
 'http://www.gutenberg.org/ebooks/search.opds', 'http://gutenberg.org/ebooks/search.opds');
UPDATE sources SET opds_url = opds_url || '/' WHERE opds_url IN (
 'https://www.gutenberg.org/ebooks.opds', 'https://gutenberg.org/ebooks.opds',
 'http://www.gutenberg.org/ebooks.opds', 'http://gutenberg.org/ebooks.opds',
 'https://www.gutenberg.org/ebooks/search.opds', 'https://gutenberg.org/ebooks/search.opds',
 'http://www.gutenberg.org/ebooks/search.opds', 'http://gutenberg.org/ebooks/search.opds');
`
