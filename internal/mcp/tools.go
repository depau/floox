package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"time"

	"github.com/depau/floox/internal/books"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxBook is one byte past the Library's limit, so Upload refuses larger files.
const maxBook = 128<<20 + 1

type bookView struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Author   string `json:"author,omitempty"`
	Format   string `json:"format"`
	Status   string `json:"status"`
	Percent  int    `json:"percent"`
	Size     int64  `json:"size"`
	Shelf    string `json:"shelf_id,omitempty"`
	Added    string `json:"added,omitempty"`
	LastRead string `json:"last_read,omitempty"`
}

func iso(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}
func view(b books.Book) bookView {
	return bookView{ID: b.ID, Title: b.Title, Author: b.Author, Format: b.Format, Status: b.Status, Percent: b.Percent,
		Size: b.Size, Shelf: b.Shelf, Added: iso(b.AddedAt), LastRead: iso(b.LastAccess)}
}

func user(req *sdk.CallToolRequest) string { return req.Extra.TokenInfo.UserID }

// fail keeps messages meant for people and hides the rest.
func fail(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return errors.New("Not found.")
	case errors.Is(err, books.ErrInvalid), errors.Is(err, books.ErrConflict), errors.Is(err, books.ErrUnavailable):
		return err
	}
	slog.Error("mcp tool failed", "error", err)
	return errors.New("Something went wrong.")
}

type listBooksIn struct {
	Status string `json:"status,omitempty" jsonschema:"unread, reading or finished"`
	Shelf  string `json:"shelf,omitempty" jsonschema:"shelf id from list_shelves, or none for books on no shelf"`
	Query  string `json:"query,omitempty" jsonschema:"words in the title or author"`
	Page   int    `json:"page,omitempty" jsonschema:"page number, from 1; 24 books per page"`
}
type listBooksOut struct {
	Books []bookView `json:"books"`
	Total int        `json:"total"`
	Pages int        `json:"pages"`
}
type idIn struct {
	ID string `json:"id" jsonschema:"book id"`
}
type shelfView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Books int    `json:"books"`
}
type shelvesOut struct {
	Shelves []shelfView `json:"shelves"`
}
type notebooksIn struct {
	Folder string `json:"folder,omitempty" jsonschema:"folder id; empty for the top level"`
	Page   int    `json:"page,omitempty" jsonschema:"page number, from 1; 24 entries per page"`
}
type entryView struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Folder  bool   `json:"folder"`
	Count   int    `json:"count" jsonschema:"notebooks in a folder, or pages in a notebook"`
	Updated string `json:"updated"`
}
type notebooksOut struct {
	Entries []entryView `json:"entries"`
	Total   int         `json:"total"`
}
type pageIn struct {
	ID   string `json:"id" jsonschema:"notebook id"`
	Page int    `json:"page,omitempty" jsonschema:"page number, from 1"`
}
type urlIn struct {
	URL      string `json:"url" jsonschema:"http or https address of the book file"`
	Filename string `json:"filename,omitempty" jsonschema:"file name with extension, when the address does not give one"`
}
type uploadIn struct {
	Filename string `json:"filename" jsonschema:"file name with extension, such as Walden.epub"`
	Content  string `json:"content_base64" jsonschema:"the file, base64-encoded"`
}
type addedOut struct {
	ID string `json:"id"`
}
type moveIn struct {
	ID    string `json:"id" jsonschema:"book id"`
	Shelf string `json:"shelf_id,omitempty" jsonschema:"shelf id from list_shelves; empty takes the book off its shelf"`
}

func (s *Service) server() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "floox", Version: "0.1.0"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "list_books", Description: "List books in the library, most recently read first."},
		func(ctx context.Context, req *sdk.CallToolRequest, in listBooksIn) (*sdk.CallToolResult, listBooksOut, error) {
			l, err := s.books.List(ctx, user(req), books.Filter{Status: in.Status, Shelf: in.Shelf, Query: in.Query, Page: in.Page})
			if err != nil {
				return nil, listBooksOut{}, fail(err)
			}
			out := listBooksOut{Books: []bookView{}, Total: l.Total, Pages: l.Pager.Pages}
			for _, b := range l.Books {
				out.Books = append(out.Books, view(b))
			}
			return nil, out, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "get_book", Description: "Get one book."},
		func(ctx context.Context, req *sdk.CallToolRequest, in idIn) (*sdk.CallToolResult, bookView, error) {
			b, err := s.books.Get(ctx, user(req), in.ID)
			if err != nil {
				return nil, bookView{}, fail(err)
			}
			return nil, view(b), nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "list_shelves", Description: "List shelves with how many books each holds."},
		func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, shelvesOut, error) {
			shelves, err := s.books.Shelves(ctx, user(req))
			if err != nil {
				return nil, shelvesOut{}, fail(err)
			}
			out := shelvesOut{Shelves: []shelfView{}}
			for _, sh := range shelves {
				out.Shelves = append(out.Shelves, shelfView{ID: sh.ID, Name: sh.Name, Books: sh.Count})
			}
			return nil, out, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "list_notebooks", Description: "List handwritten notebooks and folders, folders first."},
		func(ctx context.Context, req *sdk.CallToolRequest, in notebooksIn) (*sdk.CallToolResult, notebooksOut, error) {
			entries, total, err := s.notes.Notebooks(ctx, user(req), in.Folder, max(in.Page, 1))
			if err != nil {
				return nil, notebooksOut{}, fail(err)
			}
			out := notebooksOut{Entries: []entryView{}, Total: total}
			for _, e := range entries {
				out.Entries = append(out.Entries, entryView{ID: e.ID, Title: e.Title, Folder: e.Folder, Count: e.Count, Updated: iso(e.UpdatedAt)})
			}
			return nil, out, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "get_notebook_page", Description: "Get one notebook page as a PNG image."},
		func(ctx context.Context, req *sdk.CallToolRequest, in pageIn) (*sdk.CallToolResult, any, error) {
			png, err := s.notes.PagePNG(ctx, user(req), in.ID, max(in.Page, 1), 936)
			if err != nil {
				return nil, nil, fail(err)
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.ImageContent{Data: png, MIMEType: "image/png"}}}, nil, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "add_book_from_url", Description: "Download a book file and add it to the library."},
		func(ctx context.Context, req *sdk.CallToolRequest, in urlIn) (*sdk.CallToolResult, addedOut, error) {
			id, err := s.download(ctx, user(req), in.URL, in.Filename)
			return nil, addedOut{ID: id}, err
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "upload_book", Description: "Add a book file to the library."},
		func(ctx context.Context, req *sdk.CallToolRequest, in uploadIn) (*sdk.CallToolResult, addedOut, error) {
			raw, err := base64.StdEncoding.DecodeString(in.Content)
			if err != nil {
				return nil, addedOut{}, errors.New("content_base64 is not valid base64.")
			}
			id, err := s.books.Upload(ctx, user(req), in.Filename, bytes.NewReader(raw))
			if err != nil {
				return nil, addedOut{}, fail(err)
			}
			return nil, addedOut{ID: id}, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "move_book_to_shelf", Description: "Put a book on a shelf, or take it off its shelf."},
		func(ctx context.Context, req *sdk.CallToolRequest, in moveIn) (*sdk.CallToolResult, bookView, error) {
			err := s.books.MoveToShelf(ctx, user(req), in.ID, in.Shelf)
			var b books.Book
			if err == nil {
				b, err = s.books.Get(ctx, user(req), in.ID)
			}
			if err != nil {
				return nil, bookView{}, fail(err)
			}
			return nil, view(b), nil
		})
	return srv
}

var downloads = &http.Client{Timeout: 10 * time.Minute}

// download streams the file to a temporary file, then adds it to the library.
func (s *Service) download(ctx context.Context, userID, address, filename string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("Give an http or https address.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", fail(err)
	}
	resp, err := downloads.Do(req)
	if err != nil {
		return "", errors.New("Could not download the book.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Could not download the book: HTTP %d.", resp.StatusCode)
	}
	if filename == "" {
		if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
			filename = params["filename"]
		}
	}
	if filename == "" {
		filename = path.Base(resp.Request.URL.Path)
	}
	f, err := os.CreateTemp("", "floox-mcp-*")
	if err != nil {
		return "", fail(err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = io.Copy(f, io.LimitReader(resp.Body, maxBook)); err != nil {
		return "", errors.New("Could not download the book.")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return "", fail(err)
	}
	id, err := s.books.Upload(ctx, userID, path.Base(filename), f)
	if err != nil {
		return "", fail(err)
	}
	return id, nil
}
