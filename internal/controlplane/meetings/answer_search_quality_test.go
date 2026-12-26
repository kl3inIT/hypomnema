package meetings_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// kept is a made-up note, by its path, or a past meeting, by its title, with the questions it answers: in its own
// language, and for a Vietnamese one in English too.
type kept struct {
	note, meeting string
	text          string
	asked         string
	inEnglish     string
}

var englishSources = []kept{
	{note: "clients/northwind.md", asked: "How much does Northwind pay us each month?",
		text: "# Northwind\nRetainer of 4,500 dollars a month, billed on the first. Contact is Priya Raman in procurement. They want a single invoice for support and hosting."},
	{note: "travel.md", asked: "Which airline do I have status with?",
		text: "Prefers the aisle. Gold card with Skylark airline, number ends in 88. Passport expires in 2031. Never books a flight before nine."},
	{note: "hiring.md", asked: "What salary range did we agree for the backend engineer?",
		text: "Backend engineer: range agreed is 70 to 85 thousand. Two interviews and a paid exercise. Designer role is paused until spring."},
	{note: "servers/backup.md", asked: "How long are backups kept?",
		text: "Backups run at two each night to the Helsinki store. Kept thirty days, then deleted. Last restore drill took forty minutes."},
	{note: "brand.md", asked: "What color should the logo be on a dark page?",
		text: "The logo is teal on light and white on dark. No gradients. The typeface for headings is Inter Tight."},
	{meeting: "Harborview kickoff", asked: "When does Harborview want to go live?",
		text: "Thanks for making time today.|Let us start with the schedule.|Harborview needs to go live before the audit on March ninth.|That is tight but possible.|Their warehouse team will test the scanner first."},
	{meeting: "Pricing workshop", asked: "Why did we drop the free tier?",
		text: "Conversion from the free tier was under one percent.|Support spent half its week on free accounts.|So we drop it and offer a trial of fourteen days.|Sam will write the announcement."},
	{meeting: "Incident review", asked: "What caused the outage in the payment service?",
		text: "Payments failed for fifty minutes.|The certificate of the payment service had expired.|Nobody got the reminder since it went to an old mailbox.|We add an alert two weeks ahead."},
	{meeting: "Design sync", asked: "What did users say about onboarding?",
		text: "Six people tried the onboarding.|Four of them got lost at the step that asks for a workspace name.|They thought it was their company.|Lena will change the label."},
	{meeting: "Board prep", asked: "How many months of runway are left?",
		text: "Cash is enough for eighteen months of runway at the present burn.|The board will ask about churn.|Churn fell to two percent.|We show the hiring plan last."},
	{note: "legal.md", asked: "Who reviews contracts for us?",
		text: "Contracts go to Okafor and Partners for review, three working days. NDAs we sign ourselves with the template."},
	{meeting: "Vendor call Lumenix", asked: "What discount did Lumenix offer?",
		text: "Lumenix can do twelve percent off for a two year term.|For one year it is five percent.|They need an answer by the end of the quarter.|Shipping is extra."},
}

var vietnameseSources = []kept{
	{note: "khach-hang/an-phat.md", asked: "An Phát trả mình bao nhiêu mỗi tháng?", inEnglish: "How much does An Phat pay us per month?",
		text: "# An Phát\nPhí duy trì 60 triệu mỗi tháng, xuất hóa đơn ngày 5. Người liên hệ là chị Hạnh phòng mua hàng."},
	{note: "suc-khoe.md", asked: "Tôi bị dị ứng thuốc nào?", inEnglish: "Which medicine am I allergic to?",
		text: "Dị ứng với penicillin. Khám định kỳ vào tháng chín ở bệnh viện Hồng Đức. Chạy bộ ba buổi một tuần."},
	{note: "may-chu.md", asked: "Mật độ sao lưu cơ sở dữ liệu là bao lâu một lần?", inEnglish: "How often is the database backed up?",
		text: "Cơ sở dữ liệu được sao lưu mỗi sáu giờ, giữ mười bốn ngày. Máy chủ đặt ở Đà Nẵng. Cảnh báo gửi qua Telegram."},
	{note: "tuyen-dung.md", asked: "Khi nào nhân viên kế toán mới bắt đầu đi làm?", inEnglish: "When does the new accountant start?",
		text: "Kế toán mới tên Thảo, đi làm từ mùng 3 tháng 2. Thử việc hai tháng. Còn thiếu một bạn bán hàng ở Cần Thơ."},
	{note: "van-phong.md", asked: "Hợp đồng thuê văn phòng hết hạn lúc nào?", inEnglish: "When does the office lease expire?",
		text: "Văn phòng ở tầng 7 tòa nhà Sao Mai. Hợp đồng thuê hết hạn tháng 6 năm sau, tiền thuê tăng 5 phần trăm."},
	{meeting: "Họp dự án Bình Minh", asked: "Dự án Bình Minh bị chậm vì sao?", inEnglish: "Why is the Binh Minh project late?",
		text: "Chào mọi người, mình bắt đầu nhé.|Bình Minh đang chậm hai tuần vì bên cung cấp thép giao trễ.|Đội thi công vẫn đủ người.|Anh Dũng sẽ gọi nhà cung cấp hôm nay."},
	{meeting: "Chốt giá đại lý", asked: "Đại lý được chiết khấu bao nhiêu phần trăm?", inEnglish: "What discount do the dealers get?",
		text: "Chiết khấu cho đại lý là 18 phần trăm nếu mua trên năm trăm thùng.|Dưới mức đó là 10 phần trăm.|Vận chuyển mình chịu trong nội thành."},
	{meeting: "Họp sự cố thanh toán", asked: "Lỗi thanh toán tuần trước do đâu?", inEnglish: "What caused the payment error last week?",
		text: "Khách không thanh toán được trong bốn mươi phút.|Nguyên nhân là cổng VNPay đổi khóa mà mình chưa cập nhật.|Từ nay có người trực đổi khóa."},
	{meeting: "Phỏng vấn người dùng", asked: "Người dùng phàn nàn gì về ứng dụng?", inEnglish: "What do users complain about in the app?",
		text: "Tám người dùng thử ứng dụng.|Họ phàn nàn chữ quá nhỏ và nút đặt hàng khó tìm.|Màn hình tìm kiếm thì ai cũng thích.|Linh sửa cỡ chữ trước."},
	{meeting: "Kế hoạch quý", asked: "Mục tiêu doanh thu quý tới là bao nhiêu?", inEnglish: "What is the revenue target for next quarter?",
		text: "Doanh thu quý này được 9 tỷ.|Mục tiêu quý tới là 11 tỷ.|Cần thêm hai hợp đồng lớn.|Marketing được thêm ngân sách."},
	{note: "gia-dinh.md", asked: "Sinh nhật của Minh Khôi là ngày nào?", inEnglish: "When is Minh Khoi's birthday?",
		text: "Minh Khôi sinh ngày 14 tháng 8, thích xếp hình. Bà ngoại ăn chay ngày rằm."},
	{meeting: "Họp với luật sư", asked: "Luật sư khuyên gì về hợp đồng nhượng quyền?", inEnglish: "What did the lawyer advise about the franchise contract?",
		text: "Luật sư khuyên thêm điều khoản chấm dứt trước hạn vào hợp đồng nhượng quyền.|Phí nhượng quyền nên thu theo quý.|Bản nháp có trong tuần sau."},
}

// How many of the made-up questions find the passage that answers them among the first five (issue #3006): the
// numbers are what a search by words gives, written down, and a change that makes them lower is seen here. English
// words find a Vietnamese passage only by the names and numbers they share.
func TestHowOftenTheRightPassageIsFound(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for _, k := range slices.Concat(englishSources, vietnameseSources) {
		if k.note != "" {
			w.note(t, k.note, k.text)
		} else {
			w.held(t, k.meeting, strings.Split(k.text, "|")...)
		}
	}

	found := func(k kept, asked string) bool {
		t.Helper()

		passages, err := meetings.Passages(t.Context(), w.svc, asked, meetingstore.LeftOut{})
		require.NoError(t, err)

		first := strings.Join(strings.Fields(strings.Split(k.text, "|")[0]), " ")

		return slices.ContainsFunc(passages, func(p string) bool { return strings.Contains(p, first) })
	}

	var english, vietnamese, across int

	for _, k := range englishSources {
		if found(k, k.asked) {
			english++
		} else {
			t.Logf("English, not found: %s", k.asked)
		}
	}

	for _, k := range vietnameseSources {
		if found(k, k.asked) {
			vietnamese++
		} else {
			t.Logf("Vietnamese, not found: %s", k.asked)
		}

		if found(k, k.inEnglish) {
			across++
		} else {
			t.Logf("English to Vietnamese, not found: %s", k.inEnglish)
		}
	}

	t.Logf("of 12 each: English %d, Vietnamese %d, English to Vietnamese %d", english, vietnamese, across)
	assert.GreaterOrEqual(t, english, 12)
	assert.GreaterOrEqual(t, vietnamese, 12)
	assert.GreaterOrEqual(t, across, 1)
}
