//go:build amd64 && !purego

#include "textflag.h"
#include "go_asm.h"

// func matchRowsAVX2(s string, columns []rowColumn) (n int, exhausted bool)
// SI advances speculatively. AX advances only past a complete row.
// CX and R8 point just beyond the input and columns, respectively.
TEXT ·matchRowsAVX2(SB), NOSPLIT, $0-49
	MOVB $0, exhausted+48(FP)
	MOVQ s_base+0(FP), SI
	MOVQ s_len+8(FP), CX
	ADDQ SI, CX
	MOVQ SI, AX
	MOVQ columns_base+16(FP), DI
	MOVQ columns_len+24(FP), R8
	IMULQ $rowColumn__size, R8
	ADDQ DI, R8

	MOVL $0x22, R9
	VMOVD R9, X1
	VPBROADCASTB X1, Y1 // quote
	MOVL $0x5c, R9
	VMOVD R9, X2
	VPBROADCASTB X2, Y2 // backslash
	MOVL $0x20, R9
	VMOVD R9, X3
	VPBROADCASTB X3, Y3 // space

row:
	MOVQ DI, DX
field:
	// Reserve a byte for the value even with a full-width prefix.
	LEAQ 17(SI), R9
	CMPQ R9, CX
	JA exhausted
	VMOVDQU (SI), X0
	VPCMPEQB rowColumn_prefix(DX), X0, X4
	VPMOVMSKB X4, R10
	NOTL R10
	TESTW R10, rowColumn_mask(DX)
	JNZ done
	MOVBLZX rowColumn_size(DX), R9
	ADDQ R9, SI
	MOVBLZX (SI), R9
	INCQ SI
	CMPB rowColumn_kind(DX), $const_TypeNumber
	JE number
	CMPB R9, $0x22
	JNE done

scan:
	LEAQ 32(SI), R9
	CMPQ R9, CX
	JA exhausted
	VMOVDQU (SI), Y0
	VPCMPEQB Y0, Y1, Y4
	VPCMPEQB Y0, Y2, Y5
	// Signed comparison catches controls and all non-ASCII bytes.
	// The scalar matcher validates UTF-8 from the start of this row.
	VPCMPGTB Y0, Y3, Y6
	VPOR Y4, Y5, Y4
	VPOR Y4, Y6, Y4
	VPMOVMSKB Y4, R10
	TESTL R10, R10
	JNZ special
	MOVQ R9, SI
	JMP scan

special:
	BSFL R10, R10
	ADDQ R10, SI
	CMPB (SI), $0x22
	JNE done
	INCQ SI
	JMP next

number:
	// Match 0 or [1-9][0-9]*. The next prefix or row delimiter
	// rejects leading zeros, fractions and exponents.
	SUBL $'0', R9
	CMPL R9, $9
	JA done
	TESTL R9, R9
	JZ next
	// Leave unusually long runs to validateNumber. A late decimal
	// point or exponent should not cost a second full digit scan.
	LEAQ 32(SI), R11
digits:
	CMPQ SI, CX
	JAE exhausted
	MOVBLZX (SI), R9
	SUBL $'0', R9
	CMPL R9, $9
	JA next
	INCQ SI
	CMPQ SI, R11
	JB digits
	JMP done

next:
	ADDQ $rowColumn__size, DX
	CMPQ DX, R8
	JB field
	LEAQ 2(SI), R9
	CMPQ R9, CX
	JA exhausted
	CMPB (SI), $'}'
	JNE done
	CMPB 1(SI), $']'
	JE finish
	CMPB 1(SI), $','
	JNE done
	MOVQ R9, SI
	MOVQ SI, AX
	JMP row

finish:
	MOVQ R9, AX
	JMP done
exhausted:
	MOVB $1, exhausted+48(FP)
done:
	VZEROUPPER
	SUBQ s_base+0(FP), AX
	MOVQ AX, n+40(FP)
	RET
