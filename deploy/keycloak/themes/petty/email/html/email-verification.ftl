<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width">
  <title>Verify your email</title>
</head>
<body style="margin:0;padding:0;background:#ffffff;">
  <table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#ffffff;">
    <tr>
      <td align="center" style="padding:40px 20px;">
        <table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:560px;background:#11212d;border-radius:18px;">
          <tr>
            <td align="center" style="padding:40px 40px 36px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;">
              <img src="${url.resourcesUrl}/logo.png" width="64" height="64" alt="" style="display:block;margin:0 auto;border:0;outline:none;">
              <p style="margin:16px 0 0;font-size:28px;line-height:1;font-weight:600;letter-spacing:-0.04em;color:#ccd0cf;text-align:center;">petty</p>
              <p style="margin:28px 0 0;font-size:16px;line-height:1.5;color:#ccd0cf;text-align:left;">Confirm this address to finish creating your account.</p>
              <p style="margin:8px 0 0;font-size:14px;line-height:1.5;color:#9ba8ab;text-align:left;">The link expires in ${linkExpirationFormatter(linkExpiration)}.</p>
              <p style="margin:28px 0 0;text-align:left;">
                <a href="${link}" style="display:inline-block;background:#ccd0cf;color:#06141b;text-decoration:none;font-weight:600;font-size:15px;line-height:44px;padding:0 22px;border-radius:10px;">Verify email</a>
              </p>
              <p style="margin:24px 0 0;font-size:13px;line-height:1.5;color:#9ba8ab;text-align:left;">If you're having trouble with the button, <a href="${link}" style="color:#ccd0cf;">click here</a>.</p>
            </td>
          </tr>
        </table>
      </td>
    </tr>
  </table>
</body>
</html>
