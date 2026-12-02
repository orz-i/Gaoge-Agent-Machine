package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"strconv"
	"strings"
)

type coverageCounts struct {
	Covered uint64 `json:"covered"`
	Total   uint64 `json:"total"`
}

func (c coverageCounts) percent() float64 {
	return 100 * float64(c.Covered) / float64(c.Total)
}

func (c coverageCounts) lessThan(other coverageCounts) bool {
	leftHigh, leftLow := bits.Mul64(c.Covered, other.Total)
	rightHigh, rightLow := bits.Mul64(other.Covered, c.Total)
	return leftHigh < rightHigh || (leftHigh == rightHigh && leftLow < rightLow)
}

type coverageBlock struct {
	File                                 string
	StartLine, StartCol, EndLine, EndCol uint64
}

type coverageBlockCount struct {
	Statements uint64
	Covered    bool
}

func readCoverageProfile(path string) (counts coverageCounts, err error) {
	f, err := os.Open(path)
	if err != nil {
		return counts, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return parseCoverageProfile(f)
}

func parseCoverageProfile(input io.Reader) (coverageCounts, error) {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	if !scanner.Scan() {
		return coverageCounts{}, errors.Join(errors.New("coverage profile has no mode header"), scanner.Err())
	}
	switch scanner.Text() {
	case "mode: set", "mode: count", "mode: atomic":
	default:
		return coverageCounts{}, fmt.Errorf("invalid coverage mode header %q", scanner.Text())
	}
	blocks := make(map[coverageBlock]coverageBlockCount)
	line := 1
	for scanner.Scan() {
		line++
		if err := mergeCoverageBlock(blocks, scanner.Text()); err != nil {
			return coverageCounts{}, fmt.Errorf("coverage profile line %d: %w", line, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return coverageCounts{}, err
	}
	return countCoverageBlocks(blocks)
}

func mergeCoverageBlock(blocks map[coverageBlock]coverageBlockCount, line string) error {
	block, count, err := parseCoverageBlock(line)
	if err != nil {
		return err
	}
	if previous, ok := blocks[block]; ok {
		if previous.Statements != count.Statements {
			return fmt.Errorf("conflicting statement counts for %s:%d.%d,%d.%d", block.File, block.StartLine, block.StartCol, block.EndLine, block.EndCol)
		}
		count.Covered = count.Covered || previous.Covered
	}
	blocks[block] = count
	return nil
}

func parseCoverageBlock(line string) (coverageBlock, coverageBlockCount, error) {
	locationAndStatements, countText, ok := splitCoverageField(line)
	if !ok {
		return coverageBlock{}, coverageBlockCount{}, fmt.Errorf("invalid coverage block %q", line)
	}
	location, statementsText, ok := splitCoverageField(locationAndStatements)
	if !ok {
		return coverageBlock{}, coverageBlockCount{}, fmt.Errorf("invalid coverage block %q", line)
	}
	count, err := strconv.ParseUint(countText, 10, 64)
	if err != nil {
		return coverageBlock{}, coverageBlockCount{}, fmt.Errorf("invalid execution count %q: %w", countText, err)
	}
	statements, err := strconv.ParseUint(statementsText, 10, 64)
	if err != nil {
		return coverageBlock{}, coverageBlockCount{}, fmt.Errorf("invalid statement count %q: %w", statementsText, err)
	}
	block, err := parseCoverageLocation(location)
	return block, coverageBlockCount{Statements: statements, Covered: count > 0}, err
}

func splitCoverageField(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	index := strings.LastIndexAny(line, " \t")
	if index < 0 {
		return "", "", false
	}
	rest := strings.TrimSpace(line[:index])
	return rest, line[index+1:], rest != ""
}

func parseCoverageLocation(location string) (coverageBlock, error) {
	colon := strings.LastIndexByte(location, ':')
	if colon <= 0 || strings.ContainsRune(location[:colon], '\x00') {
		return coverageBlock{}, fmt.Errorf("invalid coverage location %q", location)
	}
	start, end, ok := strings.Cut(location[colon+1:], ",")
	if !ok {
		return coverageBlock{}, fmt.Errorf("invalid coverage location %q", location)
	}
	startLine, startCol, err := parseCoveragePosition(start)
	if err != nil {
		return coverageBlock{}, err
	}
	endLine, endCol, err := parseCoveragePosition(end)
	if err != nil {
		return coverageBlock{}, err
	}
	if startLine > endLine || (startLine == endLine && startCol > endCol) {
		return coverageBlock{}, fmt.Errorf("reversed coverage range %q", location)
	}
	return coverageBlock{File: location[:colon], StartLine: startLine, StartCol: startCol, EndLine: endLine, EndCol: endCol}, nil
}

func parseCoveragePosition(position string) (uint64, uint64, error) {
	lineText, colText, ok := strings.Cut(position, ".")
	line, lineErr := strconv.ParseUint(lineText, 10, 64)
	col, colErr := strconv.ParseUint(colText, 10, 64)
	if !ok || lineErr != nil || colErr != nil || line == 0 || col == 0 {
		return 0, 0, fmt.Errorf("invalid coverage position %q", position)
	}
	return line, col, nil
}

func countCoverageBlocks(blocks map[coverageBlock]coverageBlockCount) (coverageCounts, error) {
	var counts coverageCounts
	for _, block := range blocks {
		total, carry := bits.Add64(counts.Total, block.Statements, 0)
		if carry != 0 {
			return coverageCounts{}, errors.New("coverage statement total overflows uint64")
		}
		counts.Total = total
		if block.Covered {
			counts.Covered += block.Statements // Covered cannot exceed the checked total.
		}
	}
	if counts.Total == 0 {
		return coverageCounts{}, errors.New("coverage profile contains no statements")
	}
	return counts, nil
}
