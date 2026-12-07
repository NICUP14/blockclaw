# Document Builder: more scripts

The `docbuilder` tool runs ONLYOFFICE Document Builder 8.2.0. Read the section "Word, Excel and PowerPoint files" in this guide's SKILL.md first: how to run a script, where files go, what goes wrong. Each script below is complete and was run as it stands; change the texts and names.

Rules that hold for every script:

- One file per script: `builder.CreateFile(type)` or `builder.OpenFile(path)` first, `builder.SaveFile(type, path)` and `builder.CloseFile()` last. To make several files, run several scripts.
- `builder.SaveFile` takes the format to write, so saving is also converting: `"docx"`, `"odt"`, `"rtf"`, `"txt"`, `"pdf"`, `"xlsx"`, `"ods"`, `"csv"`, `"pptx"`, `"odp"`.
- Text is in paragraphs; a paragraph holds runs, a run holds formatting (bold, size, colour).
- A cell, row or column is reached by its address: `sheet.GetRange("B2")`, `sheet.GetRange("A1:C1")`.
- Font sizes are in half-points (`run.SetFontSize(28)` is 14 pt); positions and sizes of shapes in a presentation are in EMU (914400 per inch, 36000 per millimetre).

## Word

Bold and plain text in one paragraph, and a table:

```js
builder.CreateFile("docx");
var doc = Api.GetDocument();
var intro = doc.GetElement(0);
var bold = Api.CreateRun();
bold.AddText("Due: ");
bold.SetBold(true);
intro.AddElement(bold);
intro.AddText("31 March");
var table = Api.CreateTable(2, 3);
table.SetStyle(doc.GetStyle("Bordered"));
table.SetWidth("percent", 100);
var rows = [["Item", "Price"], ["Paper", "10"], ["Ink", "25"]];
for (var r = 0; r < rows.length; r++) {
    for (var c = 0; c < 2; c++) {
        table.GetRow(r).GetCell(c).GetContent().GetElement(0).AddText(rows[r][c]);
    }
}
doc.Push(table);
builder.SaveFile("docx", "invoice.docx");
builder.CloseFile();
```

Find and replace in an existing document, saved as a new one:

```js
builder.OpenFile("/home/claw/.claw/tasks/42/in/letter.docx");
var doc = Api.GetDocument();
doc.SearchAndReplace({ searchString: "[NAME]", replaceString: "Ana Reyes" });
builder.SaveFile("docx", "letter-filled.docx");
builder.CloseFile();
```

Values handed in with `args: ["--argument={\"name\":\"Ana Reyes\"}"]` and the script in `stdin`:

```js
builder.CreateFile("docx");
var doc = Api.GetDocument();
doc.GetElement(0).AddText("Dear " + Argument["name"] + ",");
builder.SaveFile("docx", "greeting.docx");
builder.CloseFile();
```

## Excel

Values, a formula, bold headings, a second sheet:

```js
builder.CreateFile("xlsx");
var sheet = Api.GetActiveSheet();
sheet.SetName("Costs");
sheet.GetRange("A1").SetValue("Item");
sheet.GetRange("B1").SetValue("Price");
sheet.GetRange("A1:B1").SetBold(true);
sheet.GetRange("A2").SetValue("Paper");
sheet.GetRange("B2").SetValue(10);
sheet.GetRange("A3").SetValue("Ink");
sheet.GetRange("B3").SetValue(25);
sheet.GetRange("A4").SetValue("Total");
sheet.GetRange("B4").SetValue("=SUM(B2:B3)");
sheet.SetColumnWidth(0, 20);
Api.AddSheet("Notes");
Api.GetSheet("Notes").GetRange("A1").SetValue("Prices without VAT");
builder.SaveFile("xlsx", "costs.xlsx");
builder.CloseFile();
```

Reading a value to decide what to write: `sheet.GetRange("B2").GetValue()` returns its text.

## PowerPoint

A presentation with a title slide and a second slide:

```js
builder.CreateFile("pptx");
var presentation = Api.GetPresentation();
var first = presentation.GetSlideByIndex(0);
first.RemoveAllObjects();
function textBox(slide, text, top) {
    var box = Api.CreateShape("rect", 8000000, 1200000, Api.CreateNoFill(), Api.CreateStroke(0, Api.CreateNoFill()));
    box.SetPosition(600000, top);
    box.GetDocContent().GetElement(0).AddText(text);
    slide.AddObject(box);
}
textBox(first, "Quarterly report", 2000000);
var second = Api.CreateSlide();
presentation.AddSlide(second);
textBox(second, "Sales rose in every region.", 1000000);
builder.SaveFile("pptx", "deck.pptx");
builder.CloseFile();
```

## Converting

Open in one format, save in another:

```js
builder.OpenFile("/home/claw/.claw/tasks/42/in/report.docx");
builder.SaveFile("pdf", "report.pdf");
builder.CloseFile();
```

For markdown or HTML to Word, pandoc is simpler.
