//go:build amd64 && !purego

#include "textflag.h"

// func scanStringAVX2(s string) int
TEXT ·scanStringAVX2(SB), NOSPLIT, $0-24
	MOVQ s_base+0(FP), SI
	MOVQ s_len+8(FP), CX
	XORQ AX, AX
	// Round down so every load ends at or before the end of s.
	ANDQ $-32, CX
	JZ   done

	MOVL $0x22, DX
	VMOVD DX, X1
	VPBROADCASTB X1, Y1 // quote
	MOVL $0x5c, DX
	VMOVD DX, X2
	VPBROADCASTB X2, Y2 // backslash
	MOVL $0x1f, DX
	VMOVD DX, X3
	VPBROADCASTB X3, Y3 // largest control byte

loop:
	VMOVDQU   (SI)(AX*1), Y0
	VPCMPEQB  Y0, Y1, Y4
	VPCMPEQB  Y0, Y2, Y5
	VPMAXUB   Y0, Y3, Y6
	VPCMPEQB  Y6, Y3, Y6 // unsigned max(b, 0x1f) == 0x1f
	VPOR      Y4, Y5, Y4
	VPOR      Y4, Y6, Y4
	VPMOVMSKB Y4, DX
	TESTL DX, DX
	JNZ   found
	ADDQ  $32, AX
	CMPQ  AX, CX
	JB    loop
	JMP   done

found:
	BSFL DX, DX
	ADDQ DX, AX

done:
	VZEROUPPER
	MOVQ AX, ret+16(FP)
	RET
