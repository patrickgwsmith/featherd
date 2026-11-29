package main

/*
#cgo LDFLAGS: -lsqlite3
#include <sqlite3.h>
#include <stdlib.h>

static int open_sqlar_blob(sqlite3 *db, sqlite3_int64 rowid, sqlite3_blob **out) {
	return sqlite3_blob_open(db, "main", "sqlar", "data", rowid, 0, out);
}
*/
import "C"

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"
)

const (
	defaultMaxObjectBytes int64 = 20 * 1024 * 1024
	defaultContentType          = "application/octet-stream"
	maxListKeys                 = 1000
	busyTimeoutMS               = 5000
)

var (
	errNotFound           = errors.New("object not found")
	errNoSuchBucket       = errors.New("bucket not found")
	errBucketExists       = errors.New("bucket already exists")
	errMalformedXML       = errors.New("malformed XML")
	errPreconditionFailed = errors.New("precondition failed")
	errNotModified        = errors.New("not modified")
	errObjectTooLarge     = errors.New("object too large")
	errInvalidRange       = errors.New("invalid range")
	errBadDigest          = errors.New("payload does not match Content-MD5")
	errSHA256Mismatch     = errors.New("payload does not match x-amz-content-sha256")
)

//go:embed schema.sql
var defaultSchema []byte

// Store is one bucket's SQLite Archive database.
type Store struct {
	db             *C.sqlite3
	path           string
	writable       bool
	maxObjectBytes int64
	mu             sync.Mutex

	// What the database held at schemaVersion, its PRAGMA schema_version when
	// last inspected; -1 forces another look.
	schemaVersion int64
	hasSQLAR      bool
	// metaTrusted means content_meta exists along with the sqlar triggers that
	// drop its rows when an entry is written. Without them, e.g. after
	// `sqlite3 -A -c` recreated the archive, a row may describe data that has
	// since changed, so content_meta is ignored.
	metaTrusted bool
}

// sqlarFile selects regular files (S_IFREG); sqlar also holds directory and
// symlink entries, which aren't objects.
const sqlarFile = `mode & 61440 = 32768`

// metaTriggers are the schema's triggers that keep content_meta fresh.
var metaTriggers = []string{"sqlar_insert_drops_meta", "sqlar_update_drops_meta", "sqlar_delete_drops_meta"}

// selectObjects returns a query for the regular files matching where, with
// columns rowid, key, length(data), size, sha256, content_type and mtime.
// SQLite computes length(data) without reading the data. With meta false,
// content_meta is not read.
func selectObjects(meta bool, where string) string {
	if !meta {
		return `SELECT s.rowid, s.name, length(s.data), s.sz, NULL, NULL, s.mtime FROM sqlar s WHERE ` + where
	}
	return `SELECT s.rowid, s.name, length(s.data), s.sz, m.sha256, m.content_type, s.mtime
FROM sqlar s LEFT JOIN content_meta m ON m.name = s.name
WHERE ` + where
}

const (
	whereKey  = `s.name = :key AND ` + sqlarFile
	whereList = `s.name >= :from AND s.name > :after AND (:prefix = '' OR s.name < :upper) AND ` + sqlarFile + `
ORDER BY s.name
LIMIT :limit`
	whereAfter = `s.name > :after AND ` + sqlarFile + `
ORDER BY s.name
LIMIT :limit`

	// Mode 33188 is 0100644, a regular file readable by all. Data is stored
	// uncompressed, so sz = length(data). The sqlar triggers drop the old
	// metadata when the entry is written, so the metadata goes in second.
	putEntrySQL = `INSERT INTO sqlar(name, mode, mtime, sz, data)
VALUES (:key, 33188, :mtime, length(:body), :body)
ON CONFLICT(name) DO UPDATE SET
	mode = excluded.mode,
	mtime = excluded.mtime,
	sz = excluded.sz,
	data = excluded.data`
	putMetaSQL = `INSERT INTO content_meta(name, sha256, content_type)
VALUES (:key, :sha256, :content_type)
ON CONFLICT(name) DO UPDATE SET
	sha256 = excluded.sha256,
	content_type = excluded.content_type`
	deleteSQL = `DELETE FROM sqlar WHERE name = :key AND ` + sqlarFile
)

type Object struct {
	Bucket      string
	Key         string
	Body        []byte
	Size        int
	ETag        string
	ContentType string
	// Mtime is the last write in Unix seconds, sqlar.mtime.
	Mtime int64
	// Compressed is set for a zlib-compressed sqlar entry, written by another
	// tool, which can't be read in part and so doesn't support ranges.
	Compressed bool
}

// entry is an object's sqlar row, read without its data.
type entry struct {
	Object
	rowid int64
	// stored is length(data). It is less than Size for a zlib-compressed entry.
	stored int
}

// Buckets gives the handler each bucket's database. Store returns
// errNoSuchBucket for a bucket that hasn't been created, and CreateBucket
// returns errBucketExists for one that has.
type Buckets interface {
	Store(bucket string) (*Store, error)
	CreateBucket(bucket string) error
}

// OpenStore opens the existing database at path, a SQLite Archive or an
// empty file, read-only. The first write reopens it read-write and applies
// the embedded schema, so a bucket that is only read is never modified.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, maxObjectBytes: defaultMaxObjectBytes}
	if err := s.openLocked(false); err != nil {
		return nil, err
	}
	// Fails early if the file isn't a SQLite database.
	if err := s.readyLocked(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// openLocked (re)opens the connection, read-write or read-only. It keeps
// SQLite's default rollback journal, so the database file alone always holds
// every committed write.
func (s *Store) openLocked(writable bool) error {
	cpath := C.CString(s.path)
	defer C.free(unsafe.Pointer(cpath))

	flags := C.int(C.SQLITE_OPEN_READONLY)
	if writable {
		flags = C.SQLITE_OPEN_READWRITE
	}
	var db *C.sqlite3
	if rc := C.sqlite3_open_v2(cpath, &db, flags|C.SQLITE_OPEN_FULLMUTEX, nil); rc != C.SQLITE_OK {
		msg := "open sqlite"
		if db != nil {
			msg = C.GoString(C.sqlite3_errmsg(db))
			C.sqlite3_close(db)
		}
		return errors.New(msg)
	}
	// SQLite opens a write-protected file read-only rather than failing.
	if writable && C.sqlite3_db_readonly(db, nil) == 1 {
		C.sqlite3_close(db)
		return fmt.Errorf("%s is read-only", filepath.Base(s.path))
	}
	C.sqlite3_extended_result_codes(db, 1)
	// Wait for locks held by other connections instead of failing with SQLITE_BUSY.
	C.sqlite3_busy_timeout(db, busyTimeoutMS)

	if s.db != nil {
		C.sqlite3_close(s.db)
	}
	s.db, s.writable, s.schemaVersion = db, writable, -1
	if writable {
		return s.exec("PRAGMA synchronous = FULL")
	}
	return nil
}

// readyLocked prepares the connection for a read.
func (s *Store) readyLocked() error {
	err := s.inspectLocked()
	if err != nil && !s.writable && C.sqlite3_extended_errcode(s.db) == C.SQLITE_READONLY_ROLLBACK {
		// A writer crashed mid-transaction, and only a read-write connection
		// can roll its journal back.
		if err := s.openLocked(true); err != nil {
			return err
		}
		return s.inspectLocked()
	}
	return err
}

// inspectLocked notes which of the schema's tables and triggers exist, if the
// schema has changed since it last looked.
func (s *Store) inspectLocked() error {
	version, err := s.queryInt(`PRAGMA schema_version`, nil)
	if err != nil || version == s.schemaVersion {
		return err
	}
	n, err := s.queryInt(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'sqlar'`, nil)
	if err != nil {
		return err
	}
	s.hasSQLAR = n == 1
	n, err = s.queryInt(`SELECT count(*) FROM sqlite_master
WHERE (type = 'table' AND name = 'content_meta')
	OR (type = 'trigger' AND tbl_name = 'sqlar' AND name IN (:t0, :t1, :t2))`,
		params{"t0": metaTriggers[0], "t1": metaTriggers[1], "t2": metaTriggers[2]})
	if err != nil {
		return err
	}
	s.metaTrusted = n == 1+int64(len(metaTriggers))
	s.schemaVersion = version
	return nil
}

// rollbackLocked ends a write transaction, which may have created schema it
// now undoes, so the schema is inspected again before the next use.
func (s *Store) rollbackLocked() {
	_ = s.exec("ROLLBACK")
	s.schemaVersion = -1
}

// beginWriteLocked starts a write transaction, first reopening the database
// read-write if needed, and applies the schema if any of it is missing.
func (s *Store) beginWriteLocked() (err error) {
	if !s.writable {
		if err := s.openLocked(true); err != nil {
			return err
		}
	}
	if err := s.exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.rollbackLocked()
		}
	}()
	if err := s.inspectLocked(); err != nil || s.metaTrusted {
		return err
	}
	// Rows written without the triggers in place may be stale.
	if err := s.exec("DROP TABLE IF EXISTS content_meta"); err != nil {
		return err
	}
	if err := s.exec(string(defaultSchema)); err != nil {
		return err
	}
	if err := s.inspectLocked(); err != nil {
		return err
	}
	if !s.hasSQLAR || !s.metaTrusted {
		return errors.New("schema does not create the sqlar and content_meta tables and content_meta's triggers")
	}
	return nil
}

// withWriteTxLocked runs fn inside a write transaction and commits on success,
// rolling back if fn or COMMIT fails.
func (s *Store) withWriteTxLocked(fn func() error) (err error) {
	if err := s.beginWriteLocked(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.rollbackLocked()
		}
	}()
	if err = fn(); err != nil {
		return err
	}
	return s.exec("COMMIT")
}

// withReadTxLocked runs fn inside a read transaction so schema inspection and
// all reads observe a single snapshot.
func (s *Store) withReadTxLocked(fn func() error) error {
	if err := s.exec("BEGIN"); err != nil {
		return err
	}
	defer func() { _ = s.exec("COMMIT") }()
	if err := s.inspectLocked(); err != nil {
		return err
	}
	return fn()
}

// Dir keeps one SQLite database per bucket at <path>/<bucket>.sqlite3.
// Bucket names are validated before they reach Dir, so they are safe file
// names: lowercase letters, digits, '.' and '-', with no leading '.' and no "..".
type Dir struct {
	path           string
	maxObjectBytes int64
	mu             sync.Mutex
	stores         map[string]*Store
}

func OpenDir(path string, maxObjectBytes int64) (*Dir, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	return &Dir{path: path, maxObjectBytes: maxObjectBytes, stores: map[string]*Store{}}, nil
}

// Store returns the bucket's database. As in S3, a bucket must be created
// with CreateBucket first; an unknown bucket is errNoSuchBucket.
func (d *Dir) Store(bucket string) (*Store, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s, ok := d.stores[bucket]; ok {
		return s, nil
	}
	path := d.bucketPath(bucket)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, errNoSuchBucket
	} else if err != nil {
		return nil, err
	}
	return d.openLocked(bucket, path)
}

// CreateBucket creates the bucket's database, or returns errBucketExists.
func (d *Dir) CreateBucket(bucket string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.stores[bucket]; ok {
		return errBucketExists
	}
	// O_EXCL, so a bucket created by another process isn't treated as new.
	path := d.bucketPath(bucket)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return errBucketExists
	} else if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	// SQLite treats the empty file as an empty database. It stays empty until
	// the first object is put.
	if _, err := d.openLocked(bucket, path); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

func (d *Dir) bucketPath(bucket string) string {
	return filepath.Join(d.path, bucket+".sqlite3")
}

func (d *Dir) openLocked(bucket, path string) (*Store, error) {
	s, err := OpenStore(path)
	if err != nil {
		return nil, err
	}
	s.maxObjectBytes = d.maxObjectBytes
	d.stores[bucket] = s
	return s, nil
}

func (d *Dir) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs []error
	for bucket, s := range d.stores {
		errs = append(errs, s.Close())
		delete(d.stores, bucket)
	}
	return errors.Join(errs...)
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	if rc := C.sqlite3_close(s.db); rc != C.SQLITE_OK {
		return errors.New("close sqlite")
	}
	s.db = nil
	return nil
}

func (s *Store) Put(bucket, key string, body []byte, contentType string, ifMatch *string, ifNoneMatchStar bool) (Object, error) {
	if int64(len(body)) > s.maxObjectBytes {
		return Object{}, errObjectTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	contentType = cmp.Or(contentType, defaultContentType)
	sum := sha256.Sum256(body)
	next := Object{
		Bucket:      bucket,
		Key:         key,
		Body:        bytes.Clone(body),
		Size:        len(body),
		ETag:        etagOf(sum[:]),
		ContentType: contentType,
		Mtime:       time.Now().Unix(),
	}

	err := s.withWriteTxLocked(func() error {
		if err := s.checkWritePreconditionsLocked(key, ifMatch, ifNoneMatchStar); err != nil {
			return err
		}
		values := params{
			"key":          key,
			"body":         body,
			"sha256":       sum[:],
			"content_type": contentType,
			"mtime":        next.Mtime,
		}
		for _, sql := range []string{putEntrySQL, putMetaSQL} {
			if err := s.execParams(sql, values); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Object{}, err
	}
	return next, nil
}

// checkWritePreconditionsLocked enforces If-Match and If-None-Match: * for
// Put and Delete. When neither is set it does no work.
func (s *Store) checkWritePreconditionsLocked(key string, ifMatch *string, ifNoneMatchStar bool) error {
	if ifMatch == nil && !ifNoneMatchStar {
		return nil
	}
	e, err := s.entryLocked(key)
	if errors.Is(err, errNotFound) {
		if ifMatch != nil {
			return errPreconditionFailed
		}
		return nil
	}
	if err != nil {
		return err
	}
	if ifNoneMatchStar {
		return errPreconditionFailed
	}
	if ifMatch != nil {
		etag, err := s.etagLocked(e)
		if err != nil {
			return err
		}
		if !etagMatches(*ifMatch, etag) {
			return errPreconditionFailed
		}
	}
	return nil
}

// Get returns the whole object.
func (s *Store) Get(bucket, key string) (Object, error) {
	obj, _, _, _, err := s.GetRange(bucket, key, "")
	return obj, err
}

// GetRange returns the object with Body holding only bytes [start, end) of
// it, as selected by rangeHeader, a Range header value; partial is false if
// that is the whole object. Only those bytes are read from the database, so a
// small range of a large object needs little memory. An unsatisfiable range
// is errInvalidRange, returned with the object's metadata. A compressed entry
// ignores rangeHeader and is always returned whole.
func (s *Store) GetRange(bucket, key, rangeHeader string) (obj Object, start, end int, partial bool, err error) {
	return s.GetRangeIf(bucket, key, rangeHeader, conditions{})
}

// GetRangeIf is GetRange that first checks cond against the object, before
// reading any of its data. A failed condition is errPreconditionFailed or
// errNotModified, returned with the object's metadata.
func (s *Store) GetRangeIf(bucket, key, rangeHeader string, cond conditions) (obj Object, start, end int, partial bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyLocked(); err != nil {
		return Object{}, 0, 0, false, err
	}
	// One read transaction, so the metadata and data are from the same snapshot.
	err = s.withReadTxLocked(func() error {
		e, err := s.entryLocked(key)
		if err != nil {
			return err
		}
		e.Bucket = bucket
		if cond != (conditions{}) {
			if e.ETag, err = s.etagLocked(e); err != nil {
				return err
			}
			if err := cond.check(e.ETag); err != nil {
				obj = e.Object
				return err
			}
		}
		if e.Compressed {
			rangeHeader = ""
		}
		start, end, partial, err = parseRangeHeader(rangeHeader, e.Size)
		if err != nil {
			obj = e.Object
			return err
		}
		if e.Body, err = s.readLocked(e, start, end); err != nil {
			return err
		}
		if e.ETag == "" {
			if partial {
				if e.ETag, err = s.etagLocked(e); err != nil {
					return err
				}
			} else {
				e.ETag = quoteETag(e.Body)
			}
		}
		obj = e.Object
		return nil
	})
	if err != nil {
		return obj, 0, 0, false, err
	}
	return obj, start, end, partial, nil
}

func (s *Store) Head(bucket, key string) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyLocked(); err != nil {
		return Object{}, err
	}
	e, err := s.entryLocked(key)
	if err != nil {
		return Object{}, err
	}
	if e.ETag, err = s.etagLocked(e); err != nil {
		return Object{}, err
	}
	e.Bucket = bucket
	return e.Object, nil
}

// entryLocked returns key's entry, whose ETag is empty if it has no metadata.
func (s *Store) entryLocked(key string) (entry, error) {
	if !s.hasSQLAR {
		return entry{}, errNotFound
	}
	var out entry
	err := s.withStmt(selectObjects(s.metaTrusted, whereKey), func(stmt *C.sqlite3_stmt) error {
		if err := bindParams(stmt, params{"key": key}); err != nil {
			return err
		}
		switch C.sqlite3_step(stmt) {
		case C.SQLITE_DONE:
			return errNotFound
		case C.SQLITE_ROW:
			out = scanEntry(stmt)
			return nil
		default:
			return s.lastErr()
		}
	})
	return out, err
}

// entriesAfterLocked returns up to limit regular-file entries sorting after key.
func (s *Store) entriesAfterLocked(after string, limit int) ([]entry, error) {
	var entries []entry
	err := s.withStmt(selectObjects(s.metaTrusted, whereAfter), func(stmt *C.sqlite3_stmt) error {
		if err := bindParams(stmt, params{"after": after, "limit": int64(limit)}); err != nil {
			return err
		}
		for {
			switch C.sqlite3_step(stmt) {
			case C.SQLITE_ROW:
				entries = append(entries, scanEntry(stmt))
			case C.SQLITE_DONE:
				return nil
			default:
				return s.lastErr()
			}
		}
	})
	return entries, err
}

func (s *Store) Delete(bucket, key string, ifMatch *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.writable {
		// Deleting a missing object changes nothing, so leave the database read-only.
		if err := s.readyLocked(); err != nil {
			return err
		}
		if _, err := s.entryLocked(key); errors.Is(err, errNotFound) {
			if ifMatch != nil {
				return errPreconditionFailed
			}
			return nil
		} else if err != nil {
			return err
		}
	}
	return s.withWriteTxLocked(func() error {
		if err := s.checkWritePreconditionsLocked(key, ifMatch, false); err != nil {
			return err
		}
		return s.execParams(deleteSQL, params{"key": key})
	})
}

// List returns up to limit objects under prefix whose keys sort after
// startAfter, and whether more matching objects remain.
func (s *Store) List(bucket, prefix, startAfter string, limit int) ([]Object, bool, error) {
	objects, _, truncated, err := s.ListDelimited(bucket, prefix, "", startAfter, limit)
	return objects, truncated, err
}

// ListDelimited is List, except that when delimiter is non-empty, keys that
// contain it after prefix are rolled up into common prefixes ending at its
// first occurrence. Objects and common prefixes together count towards
// limit, as in S3. A startAfter that is itself a common prefix skips every
// key under it, so a page can resume after the prefix that ended the last.
func (s *Store) ListDelimited(bucket, prefix, delimiter, startAfter string, limit int) ([]Object, []string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if limit <= 0 || limit > maxListKeys {
		limit = maxListKeys
	}
	if err := s.readyLocked(); err != nil || !s.hasSQLAR {
		return nil, nil, false, err
	}
	from := prefix
	if cp := commonPrefix(startAfter, prefix, delimiter); cp != "" && cp == startAfter {
		from = max(from, prefixUpperBound(cp))
	}
	var objects []Object
	var prefixes []string
	lastWasPrefix := false
	err := s.withStmt(selectObjects(s.metaTrusted, whereList), func(stmt *C.sqlite3_stmt) error {
		// Each common prefix restarts the scan past its keys, so a directory
		// of any size costs one index seek rather than a row per key.
		for len(objects)+len(prefixes) <= limit {
			C.sqlite3_reset(stmt)
			err := bindParams(stmt, params{
				"from":   from,
				"prefix": prefix,
				"after":  startAfter,
				"upper":  prefixUpperBound(prefix),
				// Fetch one extra row to learn whether the listing is truncated.
				"limit": int64(limit + 1 - len(objects) - len(prefixes)),
			})
			if err != nil {
				return err
			}
			restart := false
			for !restart {
				rc := C.sqlite3_step(stmt)
				if rc == C.SQLITE_DONE {
					return nil
				}
				if rc != C.SQLITE_ROW {
					return s.lastErr()
				}
				e := scanEntry(stmt)
				if cp := commonPrefix(e.Key, prefix, delimiter); cp != "" {
					// S3 filters CommonPrefixes lexicographically at StartAfter,
					// even when matching keys under that prefix sort after it.
					if cp > startAfter {
						prefixes = append(prefixes, cp)
						lastWasPrefix = true
					}
					from = prefixUpperBound(cp)
					restart = true
					continue
				}
				if e.ETag, err = s.etagLocked(e); err != nil {
					return err
				}
				e.Bucket = bucket
				objects = append(objects, e.Object)
				lastWasPrefix = false
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	if len(objects)+len(prefixes) > limit {
		if lastWasPrefix {
			prefixes = prefixes[:len(prefixes)-1]
		} else {
			objects = objects[:len(objects)-1]
		}
		return objects, prefixes, true, nil
	}
	return objects, prefixes, false, nil
}

// commonPrefix returns key up to and including the first delimiter after
// prefix, or "" if key isn't under prefix or has no delimiter after it.
func commonPrefix(key, prefix, delimiter string) string {
	if delimiter == "" || !strings.HasPrefix(key, prefix) {
		return ""
	}
	i := strings.Index(key[len(prefix):], delimiter)
	if i < 0 {
		return ""
	}
	return key[:len(prefix)+i+len(delimiter)]
}

func prefixUpperBound(prefix string) string {
	b := []byte(prefix)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] != 0xff {
			b[i]++
			return string(b[:i+1])
		}
	}
	return prefix + string(rune(0x10ffff))
}

func (s *Store) exec(sql string) error {
	csql := C.CString(sql)
	defer C.free(unsafe.Pointer(csql))
	var errmsg *C.char
	if rc := C.sqlite3_exec(s.db, csql, nil, nil, &errmsg); rc != C.SQLITE_OK {
		defer C.sqlite3_free(unsafe.Pointer(errmsg))
		return errors.New(C.GoString(errmsg))
	}
	return nil
}

// execParams runs one statement with named parameters.
func (s *Store) execParams(sql string, values params) error {
	return s.withStmt(sql, func(stmt *C.sqlite3_stmt) error {
		if err := bindParams(stmt, values); err != nil {
			return err
		}
		return stepDone(stmt)
	})
}

// queryInt returns the first column of the first row.
func (s *Store) queryInt(sql string, values params) (int64, error) {
	var n int64
	err := s.withStmt(sql, func(stmt *C.sqlite3_stmt) error {
		if err := bindParams(stmt, values); err != nil {
			return err
		}
		switch C.sqlite3_step(stmt) {
		case C.SQLITE_ROW:
			n = int64(C.sqlite3_column_int64(stmt, 0))
		case C.SQLITE_DONE:
		default:
			return s.lastErr()
		}
		return nil
	})
	return n, err
}

func (s *Store) withStmt(sql string, fn func(*C.sqlite3_stmt) error) error {
	csql := C.CString(sql)
	defer C.free(unsafe.Pointer(csql))
	var stmt *C.sqlite3_stmt
	if rc := C.sqlite3_prepare_v2(s.db, csql, -1, &stmt, nil); rc != C.SQLITE_OK {
		return s.lastErr()
	}
	defer C.sqlite3_finalize(stmt)
	return fn(stmt)
}

func (s *Store) lastErr() error {
	return errors.New(C.GoString(C.sqlite3_errmsg(s.db)))
}

// params are a statement's named parameters, without the leading ':'.
type params map[string]any

// bindParams binds every :name parameter in stmt from values.
func bindParams(stmt *C.sqlite3_stmt, values params) error {
	for i := 1; i <= int(C.sqlite3_bind_parameter_count(stmt)); i++ {
		name := strings.TrimPrefix(C.GoString(C.sqlite3_bind_parameter_name(stmt, C.int(i))), ":")
		switch v := values[name].(type) {
		case string:
			bindText(stmt, i, v)
		case []byte:
			bindBlob(stmt, i, v)
		case int64:
			C.sqlite3_bind_int64(stmt, C.int(i), C.sqlite3_int64(v))
		default:
			return fmt.Errorf("no value for SQL parameter :%s", name)
		}
	}
	return nil
}

func bindText(stmt *C.sqlite3_stmt, idx int, v string) {
	cv := C.CString(v)
	defer C.free(unsafe.Pointer(cv))
	C.sqlite3_bind_text(stmt, C.int(idx), cv, C.int(len(v)), C.SQLITE_TRANSIENT)
}

func bindBlob(stmt *C.sqlite3_stmt, idx int, v []byte) {
	if len(v) == 0 {
		// A nil blob pointer binds NULL; a zero-length zeroblob binds an empty BLOB.
		C.sqlite3_bind_zeroblob(stmt, C.int(idx), 0)
		return
	}
	C.sqlite3_bind_blob(stmt, C.int(idx), unsafe.Pointer(&v[0]), C.int(len(v)), C.SQLITE_TRANSIENT)
}

func stepDone(stmt *C.sqlite3_stmt) error {
	if rc := C.sqlite3_step(stmt); rc != C.SQLITE_DONE {
		return errors.New(C.GoString(C.sqlite3_errmsg(C.sqlite3_db_handle(stmt))))
	}
	return nil
}

// scanEntry reads a row in selectObjects' column order.
func scanEntry(stmt *C.sqlite3_stmt) entry {
	e := entry{
		Object: Object{
			Key:         columnText(stmt, 1),
			Size:        int(C.sqlite3_column_int64(stmt, 3)),
			ETag:        etagOf(columnBlob(stmt, 4)),
			ContentType: cmp.Or(columnText(stmt, 5), defaultContentType),
			Mtime:       int64(C.sqlite3_column_int64(stmt, 6)),
		},
		rowid:  int64(C.sqlite3_column_int64(stmt, 0)),
		stored: int(C.sqlite3_column_int64(stmt, 2)),
	}
	e.Compressed = e.stored > 0 && e.stored != e.Size
	if !e.Compressed {
		e.Size = e.stored
	}
	return e
}

// readLocked returns bytes [start, end) of the entry's object, reading only
// those. A compressed entry can only be read whole.
func (s *Store) readLocked(e entry, start, end int) ([]byte, error) {
	if start == end {
		return nil, nil
	}
	blob, err := s.openBlobLocked(e.rowid)
	if err != nil {
		return nil, err
	}
	defer blob.Close()
	if !e.Compressed {
		body := make([]byte, end-start)
		blob.off = start
		_, err := io.ReadFull(blob, body)
		return body, err
	}
	if start != 0 || end != e.Size {
		return nil, fmt.Errorf("key %q: compressed entries can only be read whole", e.Key)
	}
	body, err := inflate(blob, e.Size)
	if err != nil {
		return nil, fmt.Errorf("key %q: %w", e.Key, err)
	}
	return body, nil
}

// etagLocked returns e's ETag, computing it from e's data in chunks when the
// entry has no content_meta row.
func (s *Store) etagLocked(e entry) (string, error) {
	if e.ETag != "" {
		return e.ETag, nil
	}
	sum, err := s.digestLocked(e)
	if err != nil {
		return "", err
	}
	return etagOf(sum), nil
}

// digestLocked returns the SHA-256 digest of an entry's uncompressed data,
// reading it in chunks rather than all at once.
func (s *Store) digestLocked(e entry) ([]byte, error) {
	h := sha256.New()
	if e.stored > 0 {
		blob, err := s.openBlobLocked(e.rowid)
		if err != nil {
			return nil, err
		}
		defer blob.Close()
		var r io.Reader = blob
		if e.Compressed {
			zr, err := zlib.NewReader(blob)
			if err != nil {
				return nil, fmt.Errorf("key %q: inflate sqlar data: %w", e.Key, err)
			}
			defer zr.Close()
			r = io.LimitReader(zr, int64(e.Size)+1)
		}
		n, err := io.Copy(h, r)
		if err == nil && n != int64(e.Size) {
			err = fmt.Errorf("inflate sqlar data: got %d bytes, want %d", n, e.Size)
		}
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", e.Key, err)
		}
	}
	return h.Sum(nil), nil
}

// inflate returns a sqlar entry's zlib data, which must hold size bytes, and
// checks its checksum and length.
func inflate(data io.Reader, size int) ([]byte, error) {
	r, err := zlib.NewReader(data)
	if err != nil {
		return nil, fmt.Errorf("inflate sqlar data: %w", err)
	}
	defer r.Close()
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("inflate sqlar data: %w", err)
	}
	if extra, err := io.Copy(io.Discard, r); err != nil {
		return nil, fmt.Errorf("inflate sqlar data: %w", err)
	} else if extra > 0 {
		return nil, fmt.Errorf("inflate sqlar data: got %d bytes, want %d", size+int(extra), size)
	}
	return body, nil
}

// blobReader reads a sqlar row's data incrementally, so only the database
// pages holding the bytes read are loaded.
type blobReader struct {
	blob *C.sqlite3_blob
	off  int
	size int
}

func (s *Store) openBlobLocked(rowid int64) (*blobReader, error) {
	var blob *C.sqlite3_blob
	if rc := C.open_sqlar_blob(s.db, C.sqlite3_int64(rowid), &blob); rc != C.SQLITE_OK {
		return nil, s.lastErr()
	}
	return &blobReader{blob: blob, size: int(C.sqlite3_blob_bytes(blob))}, nil
}

func (r *blobReader) Read(p []byte) (int, error) {
	n := min(len(p), r.size-r.off)
	if n <= 0 {
		if len(p) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	if rc := C.sqlite3_blob_read(r.blob, unsafe.Pointer(&p[0]), C.int(n), C.int(r.off)); rc != C.SQLITE_OK {
		return 0, errors.New(C.GoString(C.sqlite3_errstr(rc)))
	}
	r.off += n
	return n, nil
}

func (r *blobReader) Close() {
	C.sqlite3_blob_close(r.blob)
}

func columnText(stmt *C.sqlite3_stmt, idx int) string {
	ptr := (*C.char)(unsafe.Pointer(C.sqlite3_column_text(stmt, C.int(idx))))
	if ptr == nil {
		return ""
	}
	return C.GoStringN(ptr, C.sqlite3_column_bytes(stmt, C.int(idx)))
}

func columnBlob(stmt *C.sqlite3_stmt, idx int) []byte {
	ptr := C.sqlite3_column_blob(stmt, C.int(idx))
	if ptr == nil {
		return nil
	}
	return C.GoBytes(ptr, C.sqlite3_column_bytes(stmt, C.int(idx)))
}

// etagOf returns the ETag served for a SHA-256 digest, or "" for no digest.
func etagOf(sum []byte) string {
	if len(sum) == 0 {
		return ""
	}
	return `"` + hex.EncodeToString(sum) + `"`
}

func quoteETag(body []byte) string {
	sum := sha256.Sum256(body)
	return etagOf(sum[:])
}
