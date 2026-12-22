package triggers

import (
	"reflect"
	"testing"
)

var (
	testAddTriggersJson = []byte(`
[
    {
        "MatchLines": [
            "/etc/fileC0",
            "/etc/fileC1"
        ],
        "Service": "svcC",
        "SortName": "sortC"
    }
]
`)
)

func TestMergeRetainAllFields(t *testing.T) {
	baseTriggers, err := Decode(testTriggersJson)
	if err != nil {
		t.Fatal(err)
	}
	addTriggers, err := Decode(testAddTriggersJson)
	if err != nil {
		t.Fatal(err)
	}
	mt := &MergeableTriggers{}
	mt.Merge(baseTriggers)
	mt.Merge(addTriggers)
	trg := mt.ExportTriggers()
	if !reflect.DeepEqual(baseTriggers.Triggers[0], trg.Triggers[0]) {
		t.Errorf("%+v != %+v", baseTriggers.Triggers[0], trg.Triggers[0])
	}
	if !reflect.DeepEqual(baseTriggers.Triggers[1], trg.Triggers[1]) {
		t.Errorf("%+v != %+v", baseTriggers.Triggers[1], trg.Triggers[1])
	}
	if !reflect.DeepEqual(addTriggers.Triggers[0], trg.Triggers[2]) {
		t.Errorf("%+v != %+v", addTriggers.Triggers[0], trg.Triggers[2])
	}
}
