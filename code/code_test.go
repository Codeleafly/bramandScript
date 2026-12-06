package code

import "testing"

func TestMake(t *testing.T) {
	tests := []struct {
		op       Opcode
		operands []int
		expected []byte
	}{
		{OpConstant, []int{65534}, []byte{byte(OpConstant), 0, 0, 0, 0, 0, 0, 255, 254}},
		{OpAdd, []int{}, []byte{byte(OpAdd)}},
		{OpGetLocal, []int{255}, []byte{byte(OpGetLocal), 0, 255}},
	}

	for _, tt := range tests {
		instruction := Make(tt.op, tt.operands...)

		if len(instruction) != len(tt.expected) {
			t.Errorf("instruction has wrong length. want=%d, got=%d",
				len(tt.expected), len(instruction))
		}

		for i, b := range tt.expected {
			if instruction[i] != tt.expected[i] {
				t.Errorf("wrong byte at pos %d. want=%d, got=%d",
					i, b, instruction[i])
			}
		}
	}
}

func TestInstructionsString(t *testing.T) {
	instructions := []Instructions{
		Make(OpAdd),
		Make(OpGetLocal, 1),
		Make(OpConstant, 2),
		Make(OpConstant, 65535),
	}

	expected := `0000 OpAdd
0001 OpGetLocal 1
0004 OpConstant 2
0013 OpConstant 65535
`

	concatted := Instructions{}
	for _, ins := range instructions {
		concatted = append(concatted, ins...)
	}

	if concatted.String() != expected {
		t.Errorf("instructions wrongly formatted.\nwant=%q\ngot=%q",
			expected, concatted.String())
	}
}

func TestOpDefLocalAndOpCallSpread(t *testing.T) {
	defIns := Make(OpDefLocal, 513)
	if len(defIns) != 3 || defIns[0] != byte(OpDefLocal) {
		t.Fatalf("unexpected OpDefLocal instruction: %v", defIns)
	}
	def, err := Lookup(byte(OpDefLocal))
	if err != nil {
		t.Fatalf("Lookup OpDefLocal failed: %v", err)
	}
	ops, n := ReadOperands(def, defIns[1:])
	if n != 2 || len(ops) != 1 || ops[0] != 513 {
		t.Fatalf("ReadOperands OpDefLocal = (%v, %d), want ([513], 2)", ops, n)
	}

	spreadIns := Make(OpCallSpread)
	if len(spreadIns) != 1 || spreadIns[0] != byte(OpCallSpread) {
		t.Fatalf("unexpected OpCallSpread instruction: %v", spreadIns)
	}
	defSpread, err := Lookup(byte(OpCallSpread))
	if err != nil {
		t.Fatalf("Lookup OpCallSpread failed: %v", err)
	}
	opsSpread, nSpread := ReadOperands(defSpread, spreadIns[1:])
	if nSpread != 0 || len(opsSpread) != 0 {
		t.Fatalf("ReadOperands OpCallSpread = (%v, %d), want ([], 0)", opsSpread, nSpread)
	}

	spawnSpreadIns := Make(OpSpawnSpread)
	if len(spawnSpreadIns) != 1 || spawnSpreadIns[0] != byte(OpSpawnSpread) {
		t.Fatalf("unexpected OpSpawnSpread instruction: %v", spawnSpreadIns)
	}
	defSpawnSpread, err := Lookup(byte(OpSpawnSpread))
	if err != nil || defSpawnSpread.Name != "OpSpawnSpread" || len(defSpawnSpread.OperandWidths) != 0 {
		t.Fatalf("Lookup OpSpawnSpread failed: def=%+v err=%v", defSpawnSpread, err)
	}
}

func TestMakeAndReadOperandsBoundsSafety(t *testing.T) {
	// Wrong operand counts must not panic
	if got := Make(OpConstant); len(got) != 0 {
		t.Errorf("Make(OpConstant) missing operand = %v, want empty", got)
	}
	if got := Make(OpAdd, 1, 2); len(got) != 0 {
		t.Errorf("Make(OpAdd, 1, 2) extra operands = %v, want empty", got)
	}
	// Out-of-range / negative operands must be rejected cleanly
	if got := Make(OpCall, 256); len(got) != 0 {
		t.Errorf("Make(OpCall, 256) overflow = %v, want empty", got)
	}
	if got := Make(OpCall, -1); len(got) != 0 {
		t.Errorf("Make(OpCall, -1) negative = %v, want empty", got)
	}
	if got := Make(OpSetLocal, 65536); len(got) != 0 {
		t.Errorf("Make(OpSetLocal, 65536) overflow = %v, want empty", got)
	}
	if got := Make(OpConstant, -5); len(got) != 0 {
		t.Errorf("Make(OpConstant, -5) negative = %v, want empty", got)
	}

	// ReadOperands with nil Definition must not panic
	if ops, n := ReadOperands(nil, []byte{1, 2}); ops != nil || n != 0 {
		t.Errorf("ReadOperands(nil) = (%v, %d), want (nil, 0)", ops, n)
	}

	// ReadOperands on truncated instruction must return only decoded operands
	def, _ := Lookup(byte(OpClosure))
	trunc := Instructions{0, 0, 0, 0, 0, 0, 0, 1} // only 8 bytes, missing 1-byte free count
	ops, n := ReadOperands(def, trunc)
	if n != 8 || len(ops) != 1 || ops[0] != 1 {
		t.Errorf("ReadOperands truncated OpClosure = (%v, %d), want ([1], 8)", ops, n)
	}
}
