package attendeeexport

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/csvtext"
	"github.com/xuri/excelize/v2"
)

func TestCSVTextNeverReadsAsAFormula(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"=1+1": "'=1+1", "+90": "'+90", "-5": "'-5", "@SUM(A1)": "'@SUM(A1)", "\tx": "'\tx", "\rx": "'\rx",
		"\nx": "'\nx", "  =1+1": "'  =1+1", "＝1+1": "'＝1+1", "－5": "'－5",
		"Ada": "Ada", "": "", "a=b": "a=b", "ayse+x@ornek.example": "ayse+x@ornek.example",
	} {
		if got := csvtext.Escape(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// What a spreadsheet would turn into a date or a number stays the text it
// is; a text that only holds a number or a month's name is left alone.
func TestCSVTextNeverReadsAsADateOrANumber(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"5.1.10", "3/4", "12-11", "10:30", "007", "0555 123 45 67", "1.234,5", "1E5", "2,5e+3", "%50", "50%", "₺100", "(12)", "2026",
		"Kasım 2026", "KASIM 2026", "3 Mart", "Mar-5", "5 Mayıs 2026", "NİSAN 5", "1.Oca", "Dec 24, 2026", " 5.1.10 ",
	} {
		if got := csvtext.Escape(in); got != "'"+in {
			t.Errorf("%q is written %q", in, got)
		}
	}
	for _, in := range []string{
		"3. sınıflar", "2026 Güz", "Kasım bülteni", "Mart", "ARTLAB 2026", "1. sınıf", "5.1.10 sürümü", "SKY-2026-0001",
	} {
		if got := csvtext.Escape(in); got != in {
			t.Errorf("%q is written %q", in, got)
		}
	}
}

func TestCSVShape(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 6, 30, 0, 0, time.UTC)
	out, err := CSV(Table{
		Columns: []Column{{Header: "Ad"}, {Header: "Sayı", Kind: Number}, {Header: "Zaman", Kind: DateTime}, {Header: "Boş", Kind: DateTime}, {Header: "Gün", Kind: Stamp}, {Header: "Sürüm"}},
		Rows:    [][]any{{"Çağrı; \"Ş\"", 3, &at, (*time.Time)(nil), "27.11.2026", "5.1.10"}, {"Ali,=1+1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := BOM + `"Ad";"Sayı";"Zaman";"Boş";"Gün";"Sürüm"` + "\r\n" +
		`"Çağrı; ""Ş""";"3";"27.11.2026 09:30";"";"27.11.2026";"'5.1.10"` + "\r\n" +
		`"Ali,=1+1";"";"";"";"";""` + "\r\n"
	if string(out) != want {
		t.Fatalf("%q", out)
	}
}

func TestXLSXCellsAndSheet(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 6, 30, 0, 0, time.UTC)
	out, err := XLSX(Table{
		Sheet:   "Ad/soyad [liste] çok uzun bir sayfa adı olsun",
		Columns: []Column{{Header: "Ad"}, {Header: "Sayı", Kind: Number}, {Header: "Zaman", Kind: DateTime}},
		Rows:    [][]any{{"=1+1", 7, &at}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()
	sheet := wb.GetSheetName(0)
	if sheet != "Ad-soyad -liste- çok uzun bir s" {
		t.Fatalf("sheet %q", sheet)
	}
	if f, _ := wb.GetCellFormula(sheet, "A2"); f != "" {
		t.Fatalf("a formula: %q", f)
	}
	if v, _ := wb.GetCellValue(sheet, "A2"); v != "=1+1" {
		t.Fatalf("text %q", v)
	}
	if typ, _ := wb.GetCellType(sheet, "B2"); typ != excelize.CellTypeUnset && typ != excelize.CellTypeNumber {
		t.Fatalf("number type %v", typ)
	}
	// Istanbul's wall clock, shown as dd.mm.yyyy hh:mm.
	if v, _ := wb.GetCellValue(sheet, "C2"); v != "27.11.2026 09:30" {
		t.Fatalf("time %q", v)
	}
	raw, _ := wb.GetCellValue(sheet, "C2", excelize.Options{RawCellValue: true})
	if !strings.HasPrefix(raw, "46353.395833") {
		t.Fatalf("serial %q", raw)
	}
}

func TestFileName(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 21, 5, 0, 0, time.UTC)
	if got := FileName("ARTLAB · Yıldız Çağı & İş Günü", "matrix", "xlsx", now); got != "artlab-yildiz-cagi-is-gunu-katilim-matrisi-20261127-0005.xlsx" {
		t.Fatalf("%q", got)
	}
	if got := FileName("!!!", "attendees", "csv", now); got != "etkinlik-katilimcilar-20261127-0005.csv" {
		t.Fatalf("%q", got)
	}
	if got := Disposition("a b.csv"); got != `attachment; filename="a b.csv"` {
		t.Fatalf("%q", got)
	}
}

// A large Event: 3 000 rows of 20 columns in both formats, well within a
// request's time.
func TestLargeTable(t *testing.T) {
	t.Parallel()
	cols := make([]Column, 20)
	for i := range cols {
		cols[i] = Column{Header: fmt.Sprintf("Sütun %d", i)}
	}
	cols[19].Kind = DateTime
	at := time.Now()
	rows := make([][]any, 3000)
	for i := range rows {
		row := make([]any, 20)
		for j := range 19 {
			row[j] = fmt.Sprintf("hücre %d-%d", i, j)
		}
		row[19] = &at
		rows[i] = row
	}
	start := time.Now()
	x, err := XLSX(Table{Sheet: "Büyük", Columns: cols, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	c, err := CSV(Table{Columns: cols, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	// A loose bound: CI runs the tests with -race on a shared machine,
	// where 3 000 rows take seconds; it only catches a quadratic slip.
	if took := time.Since(start); took > time.Minute {
		t.Fatalf("took %s", took)
	}
	t.Logf("xlsx %d bytes, csv %d bytes, %s", len(x), len(c), time.Since(start))
	wb, err := excelize.OpenReader(bytes.NewReader(x))
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()
	got, _ := wb.GetRows("Büyük")
	if len(got) != 3001 {
		t.Fatalf("%d rows", len(got))
	}
}
