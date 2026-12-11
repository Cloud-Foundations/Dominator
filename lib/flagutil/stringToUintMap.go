package flagutil

import (
	"errors"
	"sort"
	"strconv"
	"strings"
)

func (m *StringToUintMap) String() string {
	keys := make([]string, 0, len(*m))
	for key := range *m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	buffer := &strings.Builder{}
	for _, key := range keys {
		if buffer.Len() > 0 {
			buffer.WriteRune(',')
		}
		buffer.WriteString(key)
		buffer.WriteRune(':')
		buffer.WriteString(strconv.FormatUint(uint64((*m)[key]), 10))
	}
	return buffer.String()
}

func (m *StringToUintMap) Set(value string) error {
	newMap := make(map[string]uint)
	for _, entry := range strings.Split(value, ",") {
		fields := strings.Split(entry, ":")
		if len(fields) != 2 {
			return errors.New("invalid entry: " + entry)
		}
		number, err := strconv.ParseUint(fields[1], 10, 0)
		if err != nil {
			return errors.New("invalid number: " + fields[1])
		}
		newMap[fields[0]] = uint(number)
	}
	*m = newMap
	return nil
}
