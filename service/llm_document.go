package service

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const (
	llmDocumentTextLimit    = 64 << 10
	llmSpreadsheetMaxColumn = 16384
	llmSpreadsheetMaxRow    = 1048576
)

var errLLMDocumentSize = errors.New("文档解压或可读取的文本过多，请拆分后重试")

func llmDocumentText(attachment LLMAttachment) (string, error) {
	data, err := base64.StdEncoding.DecodeString(attachment.Data)
	if err != nil {
		return "", errors.New("文档数据无效，请重新添加文件")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", errors.New("无法打开文档，请检查格式或解密后重新添加")
	}
	var entries []*zip.File
	var single string
	xmlBudget := int64(16 << 20)
	switch strings.ToLower(path.Ext(attachment.Name)) {
	case ".docx":
		single = "word/document.xml"
	case ".pptx":
		entries, err = llmPresentationSlides(archive, &xmlBudget)
		if err != nil {
			return "", err
		}
	case ".xlsx":
		return llmWorkbookText(archive, &xmlBudget)
	case ".odt", ".ods", ".odp":
		single = "content.xml"
	default:
		return "", errors.New("当前文档格式不支持文本提取")
	}
	if single != "" {
		for _, file := range archive.File {
			if file.Name == single {
				entries = append(entries, file)
			}
		}
	}
	var output strings.Builder
	for _, file := range entries {
		raw, err := llmDocumentXML(file, &xmlBudget)
		if err != nil {
			return "", err
		}
		content, err := llmDocumentPlainText(raw)
		if errors.Is(err, errLLMDocumentSize) {
			return "", err
		}
		if err != nil {
			return "", errors.New("无法读取文档内容，请检查文件后重试")
		}
		content = strings.TrimSpace(content)
		if content == "" {
			continue
		}
		separator := ""
		if output.Len() > 0 {
			separator = "\n\n"
		}
		if output.Len()+len(separator)+len(content) > llmDocumentTextLimit {
			return "", errLLMDocumentSize
		}
		output.WriteString(separator)
		output.WriteString(content)
	}
	if output.Len() == 0 {
		return "", errors.New("文档中没有可读取的文本")
	}
	return output.String(), nil
}

type llmOOXMLReference struct {
	ID       string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
	StrictID string `xml:"http://purl.oclc.org/ooxml/officeDocument/relationships id,attr"`
}

func (ref llmOOXMLReference) relationshipID() string {
	if ref.ID != "" {
		return ref.ID
	}
	return ref.StrictID
}

type llmOOXMLPart struct {
	kind string
	file *zip.File
}

func llmOOXMLParts(archive *zip.Reader, source string, document any, budget *int64, invalidPart error) (map[string]llmOOXMLPart, error) {
	const transitional = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	const strict = "http://purl.oclc.org/ooxml/officeDocument/relationships/"
	files := make(map[string]*zip.File, len(archive.File))
	for _, file := range archive.File {
		files[file.Name] = file
	}
	var connections struct {
		XMLName       xml.Name `xml:"Relationships"`
		Relationships []struct {
			ID     string `xml:"Id,attr"`
			Type   string `xml:"Type,attr"`
			Target string `xml:"Target,attr"`
			Mode   string `xml:"TargetMode,attr"`
		} `xml:"Relationship"`
	}
	dir := path.Dir(source)
	for _, part := range []struct {
		name string
		data any
	}{{source, document}, {path.Join(dir, "_rels", path.Base(source)+".rels"), &connections}} {
		file := files[part.name]
		if file == nil {
			return nil, invalidPart
		}
		raw, err := llmDocumentXML(file, budget)
		if err != nil {
			return nil, err
		}
		if err := xml.Unmarshal(raw, part.data); err != nil {
			return nil, invalidPart
		}
	}

	parts := make(map[string]llmOOXMLPart)
	for _, relation := range connections.Relationships {
		if relation.ID == "" || (relation.Mode != "" && relation.Mode != "Internal") {
			continue
		}
		kind, standard := strings.CutPrefix(relation.Type, transitional)
		if !standard {
			kind, standard = strings.CutPrefix(relation.Type, strict)
		}
		if !standard {
			continue
		}
		if _, duplicate := parts[relation.ID]; duplicate {
			return nil, invalidPart
		}
		var file *zip.File
		if name := llmOOXMLTarget(dir, relation.Target); name != "" {
			file = files[name]
		}
		parts[relation.ID] = llmOOXMLPart{kind, file}
	}
	return parts, nil
}

func llmPresentationSlides(archive *zip.Reader, budget *int64) ([]*zip.File, error) {
	errPresentation := errors.New("无法读取演示文稿的幻灯片目录或文件关系")
	var presentation struct {
		XMLName xml.Name            `xml:"presentation"`
		Slides  []llmOOXMLReference `xml:"sldIdLst>sldId"`
	}
	parts, err := llmOOXMLParts(archive, "ppt/presentation.xml", &presentation, budget, errPresentation)
	if err != nil {
		return nil, err
	}
	slides := make([]*zip.File, 0, len(presentation.Slides))
	for _, slide := range presentation.Slides {
		part := parts[slide.relationshipID()]
		if part.kind != "slide" {
			continue
		}
		if part.file == nil {
			return nil, errPresentation
		}
		slides = append(slides, part.file)
	}
	return slides, nil
}

func llmWorkbookText(archive *zip.Reader, budget *int64) (string, error) {
	errWorkbook := errors.New("无法读取电子表格的工作簿或文件关系")
	var workbook struct {
		XMLName xml.Name `xml:"workbook"`
		Sheets  []struct {
			llmOOXMLReference
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	parts, err := llmOOXMLParts(archive, "xl/workbook.xml", &workbook, budget, errWorkbook)
	if err != nil {
		return "", err
	}
	var shared []string
	for _, part := range parts {
		if part.kind != "sharedStrings" {
			continue
		}
		if part.file == nil || shared != nil {
			return "", errWorkbook
		}
		raw, err := llmDocumentXML(part.file, budget)
		if err != nil {
			return "", err
		}
		shared, err = llmSpreadsheetStrings(raw)
		if err != nil {
			return "", errors.New("无法读取电子表格中的文本")
		}
	}

	var output strings.Builder
	for _, sheet := range workbook.Sheets {
		part := parts[sheet.relationshipID()]
		if part.kind != "worksheet" {
			continue
		}
		if part.file == nil || sheet.Name == "" {
			return "", errWorkbook
		}
		raw, err := llmDocumentXML(part.file, budget)
		if err != nil {
			return "", err
		}
		content, err := llmSpreadsheetText(raw, shared)
		if errors.Is(err, errLLMDocumentSize) {
			return "", err
		}
		if err != nil {
			return "", errors.New("无法读取文档内容，请检查文件后重试")
		}
		text := "工作表：" + sheet.Name
		if strings.TrimSpace(content) != "" {
			text += "\n" + strings.TrimSuffix(content, "\n")
		}
		separator := ""
		if output.Len() > 0 {
			separator = "\n\n"
		}
		if output.Len()+len(separator)+len(text) > llmDocumentTextLimit {
			return "", errLLMDocumentSize
		}
		output.WriteString(separator)
		output.WriteString(text)
	}
	if output.Len() == 0 {
		return "", errors.New("文档中没有可读取的文本")
	}
	return output.String(), nil
}

func llmOOXMLTarget(dir, target string) string {
	uri, err := url.Parse(target)
	if err != nil || uri.Scheme != "" || uri.Host != "" || uri.Path == "" ||
		strings.ContainsAny(target, "?#") || strings.ContainsAny(uri.Path, "\\\x00") {
		return ""
	}
	name := uri.EscapedPath()
	escaped := strings.ToLower(name)
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%2e") {
		return ""
	}
	if strings.HasPrefix(name, "/") {
		name = path.Clean(strings.TrimPrefix(name, "/"))
	} else {
		name = path.Join(dir, name)
	}
	if name == "." || !fs.ValidPath(name) {
		return ""
	}
	return name
}

func llmDocumentXML(file *zip.File, budget *int64) ([]byte, error) {
	if file.UncompressedSize64 > uint64(*budget) {
		return nil, errLLMDocumentSize
	}
	stream, err := file.Open()
	if err != nil {
		return nil, errors.New("无法读取文档内容")
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, *budget+1))
	if err != nil {
		return nil, errors.New("无法读取文档内容")
	}
	*budget -= int64(len(data))
	if *budget < 0 {
		return nil, errLLMDocumentSize
	}
	return data, nil
}

func llmDocumentPlainText(data []byte) (string, error) {
	const odfText = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var output strings.Builder
	odfParagraphs := 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return output.String(), nil
		}
		if err != nil {
			return "", err
		}
		switch part := token.(type) {
		case xml.StartElement:
			if part.Name.Space == odfText {
				switch part.Name.Local {
				case "p", "h":
					odfParagraphs++
				case "s":
					output.WriteByte(' ')
				case "tab":
					output.WriteByte('\t')
				case "line-break":
					output.WriteByte('\n')
				}
			} else if part.Name.Local == "t" {
				var value string
				if err := decoder.DecodeElement(&value, &part); err != nil {
					return "", err
				}
				output.WriteString(value)
			} else if part.Name.Local == "tab" || part.Name.Local == "br" {
				output.WriteByte('\n')
			}
		case xml.EndElement:
			if part.Name.Local == "p" || (part.Name.Space == odfText && part.Name.Local == "h") {
				if part.Name.Space == odfText {
					odfParagraphs--
				}
				output.WriteByte('\n')
			}
		case xml.CharData:
			if odfParagraphs > 0 {
				output.Write(part)
			}
		}
		if output.Len() > llmDocumentTextLimit {
			return "", errLLMDocumentSize
		}
	}
}

type llmSpreadsheetString struct {
	Text string `xml:"t"`
	Runs []struct {
		Text string `xml:"t"`
	} `xml:"r"`
}

func (value llmSpreadsheetString) text() string {
	var text strings.Builder
	text.WriteString(value.Text)
	for _, run := range value.Runs {
		text.WriteString(run.Text)
	}
	return text.String()
}

func llmSpreadsheetStrings(data []byte) ([]string, error) {
	var table struct {
		Strings []llmSpreadsheetString `xml:"si"`
	}
	if err := xml.Unmarshal(data, &table); err != nil {
		return nil, err
	}
	values := make([]string, 0, len(table.Strings))
	for _, item := range table.Strings {
		values = append(values, item.text())
	}
	return values, nil
}

func llmSpreadsheetText(data []byte, shared []string) (string, error) {
	var sheet struct {
		XMLName xml.Name `xml:"worksheet"`
		Rows    []struct {
			Index *uint32 `xml:"r,attr"`
			Cells []struct {
				Reference string               `xml:"r,attr"`
				Type      string               `xml:"t,attr"`
				Value     string               `xml:"v"`
				Inline    llmSpreadsheetString `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.Unmarshal(data, &sheet); err != nil {
		return "", err
	}
	var output strings.Builder
	lastRow := 0
	for _, row := range sheet.Rows {
		rowIndex := lastRow + 1
		if row.Index != nil {
			rowIndex = int(*row.Index)
		}
		if rowIndex <= lastRow || rowIndex > llmSpreadsheetMaxRow {
			return "", errors.New("电子表格的行坐标无效")
		}
		rowGap := rowIndex - lastRow - 1
		if output.Len()+rowGap >= llmDocumentTextLimit {
			return "", errLLMDocumentSize
		}
		output.WriteString(strings.Repeat("\n", rowGap))
		lastColumn := 0
		for _, cell := range row.Cells {
			column := lastColumn + 1
			if cell.Reference != "" {
				column = llmSpreadsheetColumn(cell.Reference, rowIndex)
			}
			if column <= lastColumn || column > llmSpreadsheetMaxColumn {
				return "", errors.New("电子表格的单元格坐标无效")
			}
			value := cell.Value
			switch cell.Type {
			case "s":
				index, err := strconv.Atoi(value)
				if err != nil || index < 0 || index >= len(shared) {
					return "", fmt.Errorf("invalid shared string index %q", value)
				}
				value = shared[index]
			case "inlineStr":
				value = cell.Inline.text()
			}
			gap := column - max(lastColumn, 1)
			if output.Len()+gap+len(value) > llmDocumentTextLimit {
				return "", errLLMDocumentSize
			}
			output.WriteString(strings.Repeat("\t", gap))
			output.WriteString(value)
			lastColumn = column
		}
		if output.Len() >= llmDocumentTextLimit {
			return "", errLLMDocumentSize
		}
		output.WriteByte('\n')
		lastRow = rowIndex
	}
	return output.String(), nil
}

func llmSpreadsheetColumn(reference string, rowIndex int) int {
	if len(reference) < 2 || len(reference) > 10 {
		return 0
	}
	column, i := 0, 0
	for i < len(reference) && reference[i] >= 'A' && reference[i] <= 'Z' {
		column = column*26 + int(reference[i]-'A'+1)
		i++
	}
	if i == 0 || i > 3 || i == len(reference) || reference[i] < '1' || reference[i] > '9' {
		return 0
	}
	row, err := strconv.Atoi(reference[i:])
	if err != nil || row != rowIndex {
		return 0
	}
	return column
}
