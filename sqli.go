package libinjection

import (
	"strings"
	"sync"
)

var (
	sqliStatePool    = sync.Pool{New: func() any { return new(sqliState) }}
	sqliFingerprints = buildSQLiFingerprints()
)

type sqliState struct {
	current *sqliToken

	input string

	tokenVec [maxTokens + 1]sqliToken

	length int

	flags int

	pos int

	fingerprintLen int

	statsTokens int

	fingerprint [maxTokens]byte

	needsMySQL bool
}

func sqliInit(s *sqliState, input string, flags int) {
	*s = sqliState{}

	s.input = input
	s.length = len(input)
	s.flags = flags
	s.current = &s.tokenVec[0]
}

func (s *sqliState) computeFingerprint(flags int) {
	sqliInit(s, s.input, flags)
	length := s.fold()

	if length > 2 &&
		s.tokenVec[length-1].category == sqliTokenTypeBareWord &&
		s.tokenVec[length-1].strOpen == byteTick &&
		s.tokenVec[length-1].len == 0 &&
		s.tokenVec[length-1].strClose == byteNull {
		s.tokenVec[length-1].category = sqliTokenTypeComment
	}

	for i := range length {
		c := s.tokenVec[i].category

		if c == sqliTokenTypeEvil {
			s.fingerprint[0] = sqliTokenTypeEvil
			s.fingerprintLen = 1
			s.tokenVec[0].category = sqliTokenTypeEvil
			s.tokenVec[0].val = string(sqliTokenTypeEvil)
			return
		}

		s.fingerprint[i] = c
	}

	s.fingerprintLen = length
}

//nolint:gocyclo // complexity 20, reduction tracked in #124
func (s *sqliState) merge(tokenA, tokenB *sqliToken) bool {
	if !(tokenA.category == sqliTokenTypeKeyword ||
		tokenA.category == sqliTokenTypeBareWord ||
		tokenA.category == sqliTokenTypeOperator ||
		tokenA.category == sqliTokenTypeUnion ||
		tokenA.category == sqliTokenTypeFunction ||
		tokenA.category == sqliTokenTypeExpression ||
		tokenA.category == sqliTokenTypeTSQL ||
		tokenA.category == sqliTokenTypeSQLType) {
		return false
	}

	if !(tokenB.category == sqliTokenTypeKeyword ||
		tokenB.category == sqliTokenTypeBareWord ||
		tokenB.category == sqliTokenTypeOperator ||
		tokenB.category == sqliTokenTypeUnion ||
		tokenB.category == sqliTokenTypeFunction ||
		tokenB.category == sqliTokenTypeExpression ||
		tokenB.category == sqliTokenTypeTSQL ||
		tokenB.category == sqliTokenTypeSQLType ||
		tokenB.category == sqliTokenTypeLogicOperator) {
		return false
	}

	if tokenA.len+tokenB.len+1 > tokenSize {
		return false
	}

	var buf [tokenSize]byte
	length := tokenA.copyText(buf[:])
	buf[length] = ' '
	length++
	length += tokenB.copyText(buf[length:])
	ch := searchKeyword(string(buf[:length]))
	if ch == byteNull {
		return false
	}

	tokenA.category = ch
	tokenA.len = min(length, tokenSize-1)
	tokenA.val = ""
	copy(tokenA.merged[:], buf[:tokenA.len])
	return true
}

//nolint:gocyclo // complexity 179, reduction tracked in #129
func (s *sqliState) fold() int {
	var (
		pos         = 0
		left        = 0
		more        = true
		lastComment = sqliToken{}
	)

	s.current = &s.tokenVec[0]
	for more {
		more = s.tokenize()
		if !(s.current.category == sqliTokenTypeComment ||
			s.current.category == sqliTokenTypeLeftParenthesis ||
			s.current.category == sqliTokenTypeSQLType ||
			s.current.isUnaryOp()) {
			break
		}
	}

	if !more {
		return 0
	}

	pos++

	for {
		if pos >= maxTokens {
			if (s.tokenVec[0].category == sqliTokenTypeNumber &&
				(s.tokenVec[1].category == sqliTokenTypeOperator || s.tokenVec[1].category == sqliTokenTypeComma) &&
				s.tokenVec[2].category == sqliTokenTypeLeftParenthesis &&
				s.tokenVec[3].category == sqliTokenTypeNumber &&
				s.tokenVec[4].category == sqliTokenTypeRightParenthesis) ||
				(s.tokenVec[0].category == sqliTokenTypeBareWord &&
					s.tokenVec[1].category == sqliTokenTypeOperator &&
					s.tokenVec[2].category == sqliTokenTypeLeftParenthesis &&
					(s.tokenVec[3].category == sqliTokenTypeBareWord || s.tokenVec[3].category == sqliTokenTypeNumber) &&
					s.tokenVec[4].category == sqliTokenTypeRightParenthesis) ||
				(s.tokenVec[0].category == sqliTokenTypeNumber &&
					s.tokenVec[1].category == sqliTokenTypeRightParenthesis &&
					s.tokenVec[2].category == sqliTokenTypeComma &&
					s.tokenVec[3].category == sqliTokenTypeLeftParenthesis &&
					s.tokenVec[4].category == sqliTokenTypeNumber) ||
				(s.tokenVec[0].category == sqliTokenTypeBareWord &&
					s.tokenVec[1].category == sqliTokenTypeRightParenthesis &&
					s.tokenVec[2].category == sqliTokenTypeOperator &&
					s.tokenVec[3].category == sqliTokenTypeLeftParenthesis &&
					s.tokenVec[4].category == sqliTokenTypeBareWord) {
				switch {
				case pos > maxTokens:
					s.tokenVec[1] = s.tokenVec[maxTokens]
					left = 1
					pos = 2
				default:
					pos = 1
					left = 0
				}
			}
		}

		if !more || left >= maxTokens {
			left = pos
			break
		}

		for more && pos <= maxTokens && pos-left < 2 {
			s.current = &s.tokenVec[pos]
			more = s.tokenize()
			if more {
				switch {
				case s.current.category == sqliTokenTypeComment:
					lastComment = *s.current
				default:
					lastComment.category = byteNull
					pos++
				}
			}
		}

		if pos-left < 2 {
			left = pos
			continue
		}

		switch {
		case s.tokenVec[left].category == sqliTokenTypeString && s.tokenVec[left+1].category == sqliTokenTypeString:
			pos--
			continue
		case s.tokenVec[left].category == sqliTokenTypeSemiColon && s.tokenVec[left+1].category == sqliTokenTypeSemiColon:
			pos--
			continue
		case (s.tokenVec[left].category == sqliTokenTypeOperator || s.tokenVec[left].category == sqliTokenTypeLogicOperator) &&
			(s.tokenVec[left+1].isUnaryOp() || s.tokenVec[left+1].category == sqliTokenTypeSQLType):
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeLeftParenthesis &&
			s.tokenVec[left+1].isUnaryOp():
			pos--
			if left > 0 {
				left--
			}

			continue
		case s.merge(&s.tokenVec[left], &s.tokenVec[left+1]):
			pos--
			if left > 0 {
				left--
			}

			continue
		case s.tokenVec[left].category == sqliTokenTypeSemiColon &&
			s.tokenVec[left+1].category == sqliTokenTypeFunction &&
			(s.tokenVec[left+1].text()[0] == 'I' || s.tokenVec[left+1].text()[0] == 'i') &&
			(s.tokenVec[left+1].text()[1] == 'F' || s.tokenVec[left+1].text()[1] == 'f'):
			s.tokenVec[left+1].category = sqliTokenTypeTSQL

			continue
		case (s.tokenVec[left].category == sqliTokenTypeBareWord || s.tokenVec[left].category == sqliTokenTypeVariable) &&
			s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis &&
			(toUpperCmp("USER_ID", s.tokenVec[left].text()) ||
				toUpperCmp("USER_NAME", s.tokenVec[left].text()) ||

				toUpperCmp("DATABASE", s.tokenVec[left].text()) ||
				toUpperCmp("PASSWORD", s.tokenVec[left].text()) ||
				toUpperCmp("USER", s.tokenVec[left].text()) ||

				toUpperCmp("CURRENT_USER", s.tokenVec[left].text()) ||
				toUpperCmp("CURRENT_DATE", s.tokenVec[left].text()) ||
				toUpperCmp("CURRENT_TIME", s.tokenVec[left].text()) ||
				toUpperCmp("CURRENT_TIMESTAMP", s.tokenVec[left].text()) ||
				toUpperCmp("LOCALTIME", s.tokenVec[left].text()) ||
				toUpperCmp("LOCALTIMESTAMP", s.tokenVec[left].text())):
			s.tokenVec[left].category = sqliTokenTypeFunction
			continue
		case s.tokenVec[left].category == sqliTokenTypeKeyword &&
			(toUpperCmp("IN", s.tokenVec[left].text()) ||
				toUpperCmp("NOT IN", s.tokenVec[left].text())):
			switch {
			case s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis:
				s.tokenVec[left].category = sqliTokenTypeOperator
			default:
				s.tokenVec[left].category = sqliTokenTypeBareWord
			}

			continue
		case s.tokenVec[left].category == sqliTokenTypeOperator &&
			(toUpperCmp("LIKE", s.tokenVec[left].text()) ||
				toUpperCmp("NOT LIKE", s.tokenVec[left].text())):
			if s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis && !isOperandBefore(s, left) {
				s.tokenVec[left].category = sqliTokenTypeFunction
			}
		case s.tokenVec[left].category == sqliTokenTypeSQLType &&
			(s.tokenVec[left+1].category == sqliTokenTypeBareWord ||
				s.tokenVec[left+1].category == sqliTokenTypeNumber ||
				s.tokenVec[left+1].category == sqliTokenTypeSQLType ||
				s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis ||
				s.tokenVec[left+1].category == sqliTokenTypeFunction ||
				s.tokenVec[left+1].category == sqliTokenTypeVariable ||
				s.tokenVec[left+1].category == sqliTokenTypeString):
			s.tokenVec[left] = s.tokenVec[left+1]
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeCollate && s.tokenVec[left+1].category == sqliTokenTypeBareWord:
			if strings.IndexByte(s.tokenVec[left+1].text(), '_') != -1 {
				s.tokenVec[left+1].category = sqliTokenTypeSQLType
				left = 0
			}
		case s.tokenVec[left].category == sqliTokenTypeBackslash:
			switch {
			case s.tokenVec[left+1].isArithmeticOp():
				s.tokenVec[left].category = sqliTokenTypeNumber
			default:
				s.tokenVec[left] = s.tokenVec[left+1]
				pos--
			}

			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeLeftParenthesis &&
			s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis:
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeRightParenthesis &&
			s.tokenVec[left+1].category == sqliTokenTypeRightParenthesis:
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeLeftBrace &&
			s.tokenVec[left+1].category == sqliTokenTypeBareWord:
			if s.tokenVec[left+1].len == 0 {
				s.tokenVec[left+1].category = sqliTokenTypeEvil
				return left + 2
			}

			left = 0
			pos -= 2
			continue
		case s.tokenVec[left+1].category == sqliTokenTypeRightBrace:
			pos--
			left = 0
			continue
		}

		for more && pos <= maxTokens && pos-left < 3 {
			s.current = &s.tokenVec[pos]
			more = s.tokenize()
			if more {
				switch {
				case s.current.category == sqliTokenTypeComment:
					lastComment = *s.current
				default:
					lastComment.category = byteNull
					pos++
				}
			}
		}

		if pos-left < 3 {
			left = pos
			continue
		}

		switch {
		case s.tokenVec[left].category == sqliTokenTypeNumber &&
			s.tokenVec[left+1].category == sqliTokenTypeOperator &&
			s.tokenVec[left+2].category == sqliTokenTypeNumber:
			pos -= 2
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeOperator &&
			s.tokenVec[left+1].category != sqliTokenTypeLeftParenthesis &&
			s.tokenVec[left+2].category == sqliTokenTypeOperator:
			pos -= 2
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeLogicOperator &&
			s.tokenVec[left+2].category == sqliTokenTypeLogicOperator:
			pos -= 2
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeVariable &&
			s.tokenVec[left+1].category == sqliTokenTypeOperator &&
			(s.tokenVec[left+2].category == sqliTokenTypeVariable ||
				s.tokenVec[left+2].category == sqliTokenTypeNumber ||
				s.tokenVec[left+2].category == sqliTokenTypeBareWord):
			pos -= 2
			left = 0
			continue
		case (s.tokenVec[left].category == sqliTokenTypeBareWord ||
			s.tokenVec[left].category == sqliTokenTypeNumber) &&
			s.tokenVec[left+1].category == sqliTokenTypeOperator &&
			(s.tokenVec[left+2].category == sqliTokenTypeNumber ||
				s.tokenVec[left+2].category == sqliTokenTypeBareWord):
			pos -= 2
			left = 0
			continue
		case (s.tokenVec[left].category == sqliTokenTypeBareWord ||
			s.tokenVec[left].category == sqliTokenTypeNumber ||
			s.tokenVec[left].category == sqliTokenTypeVariable ||
			s.tokenVec[left].category == sqliTokenTypeString) &&
			s.tokenVec[left+1].category == sqliTokenTypeOperator &&
			s.tokenVec[left+1].text() == "::" &&
			s.tokenVec[left+2].category == sqliTokenTypeSQLType:
			pos -= 2
			left = 0
			continue
		case (s.tokenVec[left].category == sqliTokenTypeBareWord ||
			s.tokenVec[left].category == sqliTokenTypeNumber ||
			s.tokenVec[left].category == sqliTokenTypeString ||
			s.tokenVec[left].category == sqliTokenTypeVariable) &&
			s.tokenVec[left+1].category == sqliTokenTypeComma &&
			(s.tokenVec[left+2].category == sqliTokenTypeNumber ||
				s.tokenVec[left+2].category == sqliTokenTypeBareWord ||
				s.tokenVec[left+2].category == sqliTokenTypeString ||
				s.tokenVec[left+2].category == sqliTokenTypeVariable):
			pos -= 2
			left = 0
			continue
		case (s.tokenVec[left].category == sqliTokenTypeExpression ||
			s.tokenVec[left].category == sqliTokenTypeGroup ||
			s.tokenVec[left].category == sqliTokenTypeComma) &&
			s.tokenVec[left+1].isUnaryOp() &&
			s.tokenVec[left+2].category == sqliTokenTypeLeftParenthesis:
			s.tokenVec[left+1] = s.tokenVec[left+2]
			pos--
			left = 0
			continue
		case (s.tokenVec[left].category == sqliTokenTypeKeyword ||
			s.tokenVec[left].category == sqliTokenTypeExpression ||
			s.tokenVec[left].category == sqliTokenTypeGroup) &&
			s.tokenVec[left+1].isUnaryOp() &&
			(s.tokenVec[left+2].category == sqliTokenTypeNumber ||
				s.tokenVec[left+2].category == sqliTokenTypeBareWord ||
				s.tokenVec[left+2].category == sqliTokenTypeVariable ||
				s.tokenVec[left+2].category == sqliTokenTypeString ||
				s.tokenVec[left+2].category == sqliTokenTypeFunction):
			s.tokenVec[left+1] = s.tokenVec[left+2]
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeComma &&
			s.tokenVec[left+1].isUnaryOp() &&
			(s.tokenVec[left+2].category == sqliTokenTypeNumber ||
				s.tokenVec[left+2].category == sqliTokenTypeBareWord ||
				s.tokenVec[left+2].category == sqliTokenTypeVariable ||
				s.tokenVec[left+2].category == sqliTokenTypeString):
			s.tokenVec[left+1] = s.tokenVec[left+2]
			left = 0
			pos -= 3
			continue
		case s.tokenVec[left].category == sqliTokenTypeComma &&
			s.tokenVec[left+1].isUnaryOp() &&
			s.tokenVec[left+2].category == sqliTokenTypeFunction:
			s.tokenVec[left+1] = s.tokenVec[left+2]
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeBareWord &&
			s.tokenVec[left+1].category == sqliTokenTypeDot &&
			s.tokenVec[left+2].category == sqliTokenTypeBareWord:
			pos -= 2
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeExpression &&
			s.tokenVec[left+1].category == sqliTokenTypeDot &&
			s.tokenVec[left+2].category == sqliTokenTypeBareWord:
			s.tokenVec[left+1] = s.tokenVec[left+2]
			pos--
			left = 0
			continue
		case s.tokenVec[left].category == sqliTokenTypeFunction &&
			s.tokenVec[left+1].category == sqliTokenTypeLeftParenthesis &&
			s.tokenVec[left+2].category != sqliTokenTypeRightParenthesis:
			if toUpperCmp("USER", s.tokenVec[left].text()) {
				s.tokenVec[left].category = sqliTokenTypeBareWord
			}
		}

		left++
	}

	if left < maxTokens && lastComment.category == sqliTokenTypeComment {
		s.tokenVec[left] = lastComment
		left++
	}

	if left > maxTokens {
		left = maxTokens
	}

	return left
}

func (s *sqliState) tokenize() bool {
	if s.length == 0 {
		return false
	}

	s.current.reset()

	if s.pos == 0 && (s.flags&(sqliFlagQuoteSingle|sqliFlagQuoteDouble)) != 0 {
		s.pos = s.current.parseStringCore(s.input, s.length, 0, 0, flag2Delimiter(s.flags))
		s.statsTokens++
		return true
	}

	for s.pos < s.length {
		ch := s.input[s.pos]

		s.pos = byteParsers[ch](s)

		if s.current.category != byteNull {
			s.statsTokens++
			return true
		}
	}

	return false
}

func buildSQLiFingerprints() map[string]string {
	fingerprints := make(map[string]string)
	tokenCase := [256]byte{
		'C': sqliTokenTypeComment,
		'K': sqliTokenTypeKeyword,
		'N': sqliTokenTypeBareWord,
		'O': sqliTokenTypeOperator,
		'S': sqliTokenTypeString,
		'V': sqliTokenTypeVariable,
	}

	for key, category := range sqlKeywords {
		if category != sqliTokenTypeFingerprint || len(key) < 2 || len(key) > maxTokens+1 || key[0] != '0' {
			continue
		}

		var fingerprint [maxTokens]byte
		for i := range len(key) - 1 {
			ch := key[i+1]
			if lower := tokenCase[ch]; lower != 0 {
				ch = lower
			}

			fingerprint[i] = ch
		}

		addSQLiFingerprint(fingerprints, fingerprint[:len(key)-1], 0)
	}

	return fingerprints
}

func addSQLiFingerprint(fingerprints map[string]string, fp []byte, start int) {
	text := string(fp)
	fingerprints[text] = text

	for i := start; i < len(fp); i++ {
		ch := fp[i]
		switch ch {
		case sqliTokenTypeTSQL:
			fp[i] = sqliTokenTypeSQLType
		case sqliTokenTypeFingerprint:
			fp[i] = sqliTokenTypeFunction
		default:
			continue
		}

		addSQLiFingerprint(fingerprints, fp, i+1)
		fp[i] = ch
	}
}

//nolint:gocyclo // complexity 34, reduction tracked in #127
func (s *sqliState) notWhitelist() bool {
	length := s.fingerprintLen

	if length > 1 && s.fingerprint[length-1] == sqliTokenTypeComment {
		if strings.Contains(s.input, "sp_password") {
			return true
		}
	}

	switch length {
	case 2:
		if s.fingerprint[1] == sqliTokenTypeUnion {
			return s.statsTokens != 2
		}

		if s.tokenVec[1].text()[0] == '#' {
			return false
		}

		if s.tokenVec[0].category == sqliTokenTypeBareWord &&
			s.tokenVec[1].category == sqliTokenTypeComment &&
			s.tokenVec[1].text()[0] != '/' {
			return false
		}

		if s.tokenVec[0].category == sqliTokenTypeNumber &&
			s.tokenVec[1].category == sqliTokenTypeComment &&
			s.tokenVec[1].text()[0] == '/' {
			return true
		}

		if s.tokenVec[0].category == sqliTokenTypeNumber &&
			s.tokenVec[1].category == sqliTokenTypeComment {
			if s.statsTokens > 2 {
				return true
			}

			ch := s.input[s.tokenVec[0].len]
			if ch <= 32 {
				return true
			}

			if ch == '/' && s.input[s.tokenVec[0].len+1] == '*' {
				return true
			}

			if ch == '-' && s.input[s.tokenVec[0].len+1] == '-' {
				return true
			}

			return false
		}

		if s.tokenVec[1].len > 2 && s.tokenVec[1].text()[0] == '-' {
			return false
		}

	case 3:
		switch string(s.fingerprint[:length]) {
		case "sos", "s&s":
			if s.tokenVec[0].strOpen == byteNull &&
				s.tokenVec[2].strClose == byteNull &&
				s.tokenVec[0].strClose == s.tokenVec[2].strOpen {
				return true
			}

			return false
		case "s&n", "n&1", "1&1", "1&v", "1&s":
			if s.statsTokens == 3 {
				return false
			}
		}

		if s.tokenVec[1].category == sqliTokenTypeKeyword && (s.tokenVec[1].len < 5 || !toUpperCmp("INTO", s.tokenVec[1].text()[:4])) {
			return false
		}
	}

	return true
}

func (s *sqliState) checkFingerprint() string {
	fingerprint := sqliFingerprints[string(s.fingerprint[:s.fingerprintLen])]
	if fingerprint == "" || !s.notWhitelist() {
		return ""
	}

	return fingerprint
}

//nolint:gocyclo // complexity 11, reduction tracked in #122
func (s *sqliState) check(input string) string {
	s.input = input
	s.computeFingerprint(sqliFlagQuoteNone | sqliFlagSQLAnsi)
	if fingerprint := s.checkFingerprint(); fingerprint != "" {
		return fingerprint
	}

	if s.needsMySQL {
		s.computeFingerprint(sqliFlagQuoteNone | sqliFlagSQLMysql)
		if fingerprint := s.checkFingerprint(); fingerprint != "" {
			return fingerprint
		}
	}

	if strings.IndexByte(s.input, byteSingle) != -1 {
		s.computeFingerprint(sqliFlagQuoteSingle | sqliFlagSQLAnsi)
		if fingerprint := s.checkFingerprint(); fingerprint != "" {
			return fingerprint
		}

		if s.needsMySQL {
			s.computeFingerprint(sqliFlagQuoteSingle | sqliFlagSQLMysql)
			if fingerprint := s.checkFingerprint(); fingerprint != "" {
				return fingerprint
			}
		}
	}

	if strings.IndexByte(s.input, byteDouble) != -1 {
		s.computeFingerprint(sqliFlagQuoteDouble | sqliFlagSQLMysql)
		if fingerprint := s.checkFingerprint(); fingerprint != "" {
			return fingerprint
		}
	}

	return ""
}

func IsSQLi(input string) (bool, string) {
	if input == "" {
		return false, ""
	}

	state := sqliStatePool.Get().(*sqliState)
	defer func() {
		state.input = ""
		for i := range state.tokenVec {
			state.tokenVec[i].val = ""
		}

		sqliStatePool.Put(state)
	}()

	if fingerprint := state.check(input); fingerprint != "" {
		return true, fingerprint
	}

	return false, ""
}

func isOperandBefore(s *sqliState, left int) bool {
	if left == 0 {
		return false
	}
	switch s.tokenVec[left-1].category {
	case sqliTokenTypeNumber, sqliTokenTypeString, sqliTokenTypeBareWord,
		sqliTokenTypeVariable, sqliTokenTypeRightParenthesis:
		return true
	}
	return false
}
