package exitproto

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadVectors(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	path := filepath.Join("..", "testdata", "fips-exit", "30b1afa", name+".json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var out map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &out), "vector %s", name)
	return out
}

func TestMessageVectors(t *testing.T) {
	raw := loadVectors(t, "tokens")
	var caseData struct {
		Exit    string `json:"exit"`
		Report  string `json:"report"`
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(raw["message"], &caseData))
	exit, err := Hex32(caseData.Exit)
	require.NoError(t, err)
	report, err := Hex32(caseData.Report)
	require.NoError(t, err)
	nonce, err := Hex32(caseData.Nonce)
	require.NoError(t, err)
	assert.Equal(t, caseData.Message, hex.EncodeToString(Message(exit, report, nonce)))
}

func TestSplitVectors(t *testing.T) {
	raw := loadVectors(t, "tokens")
	var cases []struct {
		Sat    uint64   `json:"sat"`
		Tokens []uint64 `json:"tokens"`
	}
	require.NoError(t, json.Unmarshal(raw["split"], &cases))
	for _, c := range cases {
		assert.Equal(t, c.Tokens, Split(c.Sat), "split(%d)", c.Sat)
	}
}

func tokenKeys(t *testing.T) ([]*Key, string) {
	t.Helper()
	raw := loadVectors(t, "tokens")
	var keys []struct {
		Sat uint64 `json:"sat"`
		Der string `json:"der"`
		ID  string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(raw["keys"], &keys))
	out := make([]*Key, 0, len(keys))
	for _, k := range keys {
		der, err := base64.StdEncoding.DecodeString(k.Der)
		require.NoError(t, err)
		key, err := ParseKey(der, k.Sat)
		require.NoError(t, err, "key %d sat", k.Sat)
		assert.Equal(t, k.ID, hex.EncodeToString(key.ID[:]))
		out = append(out, key)
	}
	var keySet string
	require.NoError(t, json.Unmarshal(raw["key_set"], &keySet))
	assert.Equal(t, keySet, KeySetID(out))
	return out, keySet
}

func TestKeyVectors(t *testing.T) {
	keys, _ := tokenKeys(t)
	require.Len(t, keys, len(Denominations))
	for i, sat := range Denominations {
		assert.Equal(t, sat, keys[i].Sat)
	}
}

func TestNotKeysVectors(t *testing.T) {
	raw := loadVectors(t, "tokens")
	var cases []struct {
		Case string `json:"case"`
		DER  string `json:"der"`
	}
	require.NoError(t, json.Unmarshal(raw["not_keys"], &cases))
	for _, c := range cases {
		der, err := base64.StdEncoding.DecodeString(c.DER)
		require.NoError(t, err)
		_, err = ParseKey(der, 1)
		assert.Error(t, err, c.Case)
	}
}

func TestTokenVectors(t *testing.T) {
	keys, _ := tokenKeys(t)
	raw := loadVectors(t, "tokens")
	var cases []struct {
		Case    string `json:"case"`
		Message string `json:"message"`
		Sat     uint64 `json:"sat"`
		Token   string `json:"token"`
		Valid   bool   `json:"valid"`
	}
	require.NoError(t, json.Unmarshal(raw["tokens"], &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		message, err := hex.DecodeString(c.Message)
		require.NoError(t, err)
		signature, err := base64.StdEncoding.DecodeString(c.Token)
		require.NoError(t, err)
		var key *Key
		for _, k := range keys {
			if k.Sat == c.Sat {
				key = k
			}
		}
		require.NotNil(t, key, "no key for %d sat", c.Sat)
		assert.Equal(t, c.Valid, VerifyMessage(key, message, signature), c.Case)
	}
}

type certCase struct {
	Case      string     `json:"case"`
	CreatedAt uint64     `json:"created_at"`
	Period    *uint64    `json:"period"`
	KeySet    *string    `json:"key_set"`
	Tags      [][]string `json:"tags"`
}

func TestCertificateVectors(t *testing.T) {
	raw := loadVectors(t, "tokens")
	var certs struct {
		Write []certCase `json:"write"`
		Read  []certCase `json:"read"`
	}
	require.NoError(t, json.Unmarshal(raw["certificates"], &certs))
	require.NotEmpty(t, certs.Write)
	require.NotEmpty(t, certs.Read)

	for _, c := range append(certs.Write, certs.Read...) {
		cert, err := ReadCertificateTags(c.Tags, c.CreatedAt)
		if len(c.Tags) == 0 || c.Period == nil {
			assert.Error(t, err, c.Case)
			continue
		}
		require.NoError(t, err, c.Case)
		assert.Equal(t, *c.Period, cert.Period, c.Case)
		if c.KeySet != nil {
			assert.Equal(t, *c.KeySet, cert.KeySet(), c.Case)
		}
	}
}

func TestKeysOfVectors(t *testing.T) {
	raw := loadVectors(t, "tokens")
	var cases []struct {
		Case         string `json:"case"`
		Period       uint64 `json:"period"`
		Keys         string `json:"keys"`
		Certificates []struct {
			Period uint64   `json:"period"`
			Keys   []string `json:"keys"`
		} `json:"certificates"`
	}
	require.NoError(t, json.Unmarshal(raw["keys_of"], &cases))
	for _, c := range cases {
		var certs []*Certificate
		for _, cc := range c.Certificates {
			cert := &Certificate{Period: cc.Period}
			for i, derText := range cc.Keys {
				der, err := base64.StdEncoding.DecodeString(derText)
				require.NoError(t, err)
				key, err := ParseKey(der, Denominations[i])
				require.NoError(t, err)
				cert.Keys = append(cert.Keys, key)
			}
			certs = append(certs, cert)
		}
		assert.Equal(t, c.Keys, KeysOf(certs, c.Period), c.Case)
	}
}

type reportCase struct {
	Case      string     `json:"case"`
	CreatedAt uint64     `json:"created_at"`
	Tags      [][]string `json:"tags"`
	Report    *struct {
		Exit    string `json:"exit"`
		Problem string `json:"problem"`
		Tokens  []struct {
			Key       string `json:"key"`
			Nonce     string `json:"nonce"`
			Signature string `json:"signature"`
		} `json:"tokens"`
	} `json:"report"`
}

func reportNow(t *testing.T) uint64 {
	t.Helper()
	raw := loadVectors(t, "reports")
	var now uint64
	require.NoError(t, json.Unmarshal(raw["now"], &now))
	return now
}

func TestReportReadVectors(t *testing.T) {
	now := reportNow(t)
	raw := loadVectors(t, "reports")
	var cases []reportCase
	require.NoError(t, json.Unmarshal(raw["read"], &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		report, err := ReadReportTags(c.Tags, c.CreatedAt, now)
		if c.Report == nil {
			assert.Error(t, err, c.Case)
			continue
		}
		require.NoError(t, err, c.Case)
		assert.Equal(t, c.Report.Problem, string(report.Problem), c.Case)
		assert.Len(t, report.Tokens, len(c.Report.Tokens), c.Case)
	}
}

func TestReportWeightVectors(t *testing.T) {
	now := reportNow(t)
	raw := loadVectors(t, "reports")
	var cases []struct {
		Case      string     `json:"case"`
		Author    string     `json:"author"`
		Certified bool       `json:"certified"`
		Weight    uint64     `json:"weight"`
		Tags      [][]string `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(raw["weight"], &cases))
	keys, _ := tokenKeys(t)
	cert := &Certificate{Period: 700, Keys: keys}
	for _, c := range cases {
		createdAt := expirationOf(t, c.Tags) - ReportLifetime
		report, err := ReadReportTags(c.Tags, createdAt, now)
		require.NoError(t, err, c.Case)
		author, err := Hex32(c.Author)
		require.NoError(t, err)
		var certs []*Certificate
		if c.Certified {
			certs = []*Certificate{cert}
		}
		assert.Equal(t, c.Weight, report.Weight(author, certs), c.Case)
	}
}

func expirationOf(t *testing.T, tags [][]string) uint64 {
	t.Helper()
	for _, tag := range tags {
		if len(tag) == 2 && tag[0] == "expiration" {
			n, err := strconv.ParseUint(tag[1], 10, 64)
			require.NoError(t, err)
			return n
		}
	}
	t.Fatal("no expiration tag")
	return 0
}

func summaryCertificate(t *testing.T, raw map[string]json.RawMessage) *Certificate {
	t.Helper()
	var certs struct {
		Certificates []struct {
			Period uint64   `json:"period"`
			Keys   []string `json:"keys"`
		} `json:"certificates"`
	}
	require.NoError(t, json.Unmarshal(raw["summary"], &certs))
	require.NotEmpty(t, certs.Certificates)
	c := certs.Certificates[0]
	cert := &Certificate{Period: c.Period}
	for i, derText := range c.Keys {
		der, err := base64.StdEncoding.DecodeString(derText)
		require.NoError(t, err)
		key, err := ParseKey(der, Denominations[i])
		require.NoError(t, err)
		cert.Keys = append(cert.Keys, key)
	}
	return cert
}

func TestReportSummaryVectors(t *testing.T) {
	now := reportNow(t)
	raw := loadVectors(t, "reports")
	var exitText string
	require.NoError(t, json.Unmarshal(raw["exit"], &exitText))
	exit, err := Hex32(exitText)
	require.NoError(t, err)
	cert := summaryCertificate(t, raw)

	var cases struct {
		Cases []struct {
			Case    string `json:"case"`
			Reports []struct {
				Author    string     `json:"author"`
				CreatedAt uint64     `json:"created_at"`
				ID        string     `json:"id"`
				Tags      [][]string `json:"tags"`
			} `json:"reports"`
			Summary struct {
				Count     int      `json:"count"`
				Sat       uint64   `json:"sat"`
				ByProblem [][]any  `json:"by_problem"`
				Authors   []string `json:"authors"`
			} `json:"summary"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw["summary"], &cases))
	require.NotEmpty(t, cases.Cases)
	for _, c := range cases.Cases {
		var reads []ReadReportEvent
		for _, r := range c.Reports {
			author, err := Hex32(r.Author)
			require.NoError(t, err)
			id, err := Hex32(r.ID)
			require.NoError(t, err)
			report, err := ReadReportTags(r.Tags, r.CreatedAt, now)
			require.NoError(t, err)
			reads = append(reads, ReadReportEvent{Author: author, CreatedAt: r.CreatedAt, ID: id, Report: report})
		}
		summary := SummaryOf(exit, reads, []*Certificate{cert}, now)
		assert.Equal(t, c.Summary.Count, summary.Count, c.Case)
		assert.Equal(t, c.Summary.Sat, summary.Sat, c.Case)
		assert.Len(t, summary.Authors, len(c.Summary.Authors), c.Case)
		for _, pair := range c.Summary.ByProblem {
			word, _ := pair[0].(string)
			count, _ := pair[1].(float64)
			assert.Equal(t, int(count), summary.ByProblem[Problem(word)], "%s: %s", c.Case, word)
		}
	}
}

func TestNameProofVectors(t *testing.T) {
	raw := loadVectors(t, "reports")
	var names struct {
		Proofs []struct {
			Case     string `json:"case"`
			Report   string `json:"report"`
			Reporter string `json:"reporter"`
			Exit     string `json:"exit"`
			Proof    string `json:"proof"`
			Valid    bool   `json:"valid"`
		} `json:"proofs"`
	}
	require.NoError(t, json.Unmarshal(raw["names"], &names))
	cases := names.Proofs
	require.NotEmpty(t, cases)
	for _, c := range cases {
		report, err := Hex32(c.Report)
		require.NoError(t, err)
		reporter, err := Hex32(c.Reporter)
		require.NoError(t, err)
		exit, err := Hex32(c.Exit)
		require.NoError(t, err)
		proofBytes, err := hex.DecodeString(c.Proof)
		require.NoError(t, err)
		var proof [64]byte
		copy(proof[:], proofBytes)
		name := &Name{Report: report, Exit: exit, Proof: proof}
		assert.Equal(t, c.Valid, name.Verify(reporter), c.Case)
	}
}

func TestOTSReadVectors(t *testing.T) {
	raw := loadVectors(t, "stamps")
	var cases []struct {
		Case     string `json:"case"`
		OTS      string `json:"ots"`
		Attested *struct {
			Digest  string `json:"digest"`
			Message string `json:"message"`
			Height  uint32 `json:"height"`
		} `json:"attested"`
	}
	require.NoError(t, json.Unmarshal(raw["read"], &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		data, err := base64.StdEncoding.DecodeString(c.OTS)
		require.NoError(t, err)
		attested, err := ReadOTS(data)
		if c.Attested == nil {
			assert.Error(t, err, c.Case)
			continue
		}
		require.NoError(t, err, c.Case)
		assert.Equal(t, c.Attested.Digest, hex.EncodeToString(attested.Digest[:]), c.Case)
		assert.Equal(t, c.Attested.Message, hex.EncodeToString(attested.Message), c.Case)
		assert.Equal(t, c.Attested.Height, attested.Height, c.Case)
	}
}

func TestProofReadVectors(t *testing.T) {
	raw := loadVectors(t, "stamps")
	var cases []struct {
		Case        string     `json:"case"`
		Tags        [][]string `json:"tags"`
		Content     string     `json:"content"`
		Certificate *string    `json:"certificate"`
	}
	require.NoError(t, json.Unmarshal(raw["proof"], &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		proof, err := ReadProofTags(c.Tags, c.Content)
		if c.Certificate == nil {
			assert.Error(t, err, c.Case)
			continue
		}
		require.NoError(t, err, c.Case)
		assert.Equal(t, *c.Certificate, hex.EncodeToString(proof.Certificate[:]), c.Case)
	}
}

func TestHeaderAndAgeVectors(t *testing.T) {
	raw := loadVectors(t, "stamps")
	var headerCases []struct {
		Case       string `json:"case"`
		Header     string `json:"header"`
		MostTarget string `json:"most_target"`
		Hash       string `json:"hash"`
		Time       uint64 `json:"time"`
		Work       bool   `json:"work"`
	}
	require.NoError(t, json.Unmarshal(raw["headers"], &headerCases))
	for _, c := range headerCases {
		header, err := hex.DecodeString(c.Header)
		require.NoError(t, err)
		mostBytes, err := hex.DecodeString(c.MostTarget)
		require.NoError(t, err)
		var most [32]byte
		copy(most[:], mostBytes)
		hash, err := BlockHash(header)
		require.NoError(t, err)
		assert.Equal(t, c.Hash, hex.EncodeToString(hash[:]), c.Case)
		assert.Equal(t, c.Time, BlockTime(header), c.Case)
		assert.Equal(t, c.Work, ProofOfWork(header, &most), c.Case)
	}

	var ageCases []struct {
		Case    string            `json:"case"`
		Now     uint64            `json:"now"`
		Headers map[string]string `json:"headers"`
		Age     *struct {
			Since     uint64 `json:"since"`
			First     uint64 `json:"first"`
			Certified uint64 `json:"certified"`
			Periods   uint64 `json:"periods"`
		} `json:"age"`
		Certificates []struct {
			ID     string `json:"id"`
			Period uint64 `json:"period"`
		} `json:"certificates"`
		Proofs []struct {
			Certificate string `json:"certificate"`
			Height      uint32 `json:"height"`
			Message     string `json:"message"`
		} `json:"proofs"`
	}
	require.NoError(t, json.Unmarshal(raw["age"], &ageCases))
	require.NotEmpty(t, ageCases)
	for _, c := range ageCases {
		headers := map[uint32][]byte{}
		for height, text := range c.Headers {
			rawHeader, err := hex.DecodeString(text)
			require.NoError(t, err)
			n, err := strconv.ParseUint(height, 10, 32)
			require.NoError(t, err)
			headers[uint32(n)] = rawHeader
		}
		var certs []AgeCertificate
		for _, cert := range c.Certificates {
			id, err := Hex32(cert.ID)
			require.NoError(t, err)
			certs = append(certs, AgeCertificate{ID: id, Certificate: &Certificate{Period: cert.Period}})
		}
		var proofs []*Proof
		for _, p := range c.Proofs {
			id, err := Hex32(p.Certificate)
			require.NoError(t, err)
			msg, err := hex.DecodeString(p.Message)
			require.NoError(t, err)
			proofs = append(proofs, &Proof{Certificate: id, Attested: &Attested{Height: p.Height, Message: msg}})
		}
		age, ok := AgeOf(certs, proofs, func(height uint32) ([]byte, bool) {
			h, exists := headers[height]
			return h, exists
		}, c.Now)
		if c.Age == nil {
			assert.False(t, ok, c.Case)
			continue
		}
		require.True(t, ok, c.Case)
		assert.Equal(t, c.Age.Since, age.Since, c.Case)
		assert.Equal(t, c.Age.First, age.First, c.Case)
		assert.Equal(t, c.Age.Certified, age.Certified, c.Case)
		assert.Equal(t, c.Age.Periods, age.Periods, c.Case)
	}
}
