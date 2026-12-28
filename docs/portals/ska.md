# Request map: Sotsiaalkindlustusamet self-service

Portal: `https://iseteenindus.sotsiaalkindlustusamet.ee`. Measured on 2026-12-28 with the owner's login through a throwaway build, GET requests only. The full table at the end comes from the public code of the pages; a request that is only there was **not called**.

## Session

- Login: `/auth/login` → GovSSO → the usual TARA page. No extra hosts.
- Cookies: `SESSION` (path `/`), `XSRF-TOKEN` (path `/`). No other cookie was set after the login.
- `GET /auth/session/userinfo` → `{app, familyName, givenName, name, personalCode, representations:[{customer:{code,id,name,type:"NATURAL"}, types:[str]}], roles:[], scope, sessionExpiry (ms), userId}`. 401 without a session. It does **not** extend the session.
- `GET /auth/session/userinfo?userActive=true` extends it to 10 minutes from now. This is what the page sends after user activity. With an extension every few minutes the session was alive for at least 45 minutes; the total limit is not measured.
- **Every data request goes through the prefix `/auth/gateway`**: `/auth/gateway/benefit/portal/api/benefits`. Without the prefix the answer is 401 with an HTML body, also with a live session.
- An unknown path, or a request without a required argument, may answer **200 with `text/html`**, or 400 with HTML. A tool must check that the body is JSON.
- A write needs the header `X-XSRF-TOKEN` with the value of the cookie (from the page's code, not measured).
- Acting for another person: the page adds the header `Represented-Id: <customer.id>` to every request (from the code, not measured).

## Measured reads (prefix `/auth/gateway` left out)

| Request | What it gives | Shape |
|---|---|---|
| `/benefit/portal/api/benefits` | all benefits, granted and ended | `[{uuid, type, typeGroup, domain, status, statusFrom, startOn, endOn, amount:str, amountType:GROSS\|NET, currency, periodType:IGAKUINE\|YHEKORDNE, subjectPersons:[{id,fullName}], combinedOfferings:[], migrated}]` |
| `/benefit/portal/api/benefits/{uuid}` | one benefit with its decisions | the same plus `decisions:[{decisionId, decisionCode, documentNumber, benefitCode, startAt, files:[{id,fileName}], subDecisions}]`, `payoutInfo:{bank,owner,value}`, `combinedOfferings:[{id, offeringType, statusChanged}]` |
| `/benefit/portal/api/benefits/filter-options` | filter values | `{basisPersons:[{id,fullName}], typeGroups:[str]}` |
| `/parental-benefit/portal/api/payout-notice/all?page&size&sort=payoutDate,desc` | payments of family benefits; `sort` is required (500 without it) | `{content:[{id, payoutDate, payoutAmount, confirmationDate, canceled, closingInfo:{closed,closingTime}, receiverId}], totalElements, totalPages}` |
| `/parental-benefit/portal/api/payout-notice/{id}` | how one payment was calculated | `{payoutDate, totalPayableAmount, payoutNoticeDetails:{incomeTax:{…}, payoutChannel:{…}, payoutMonthlyTotals:[{benefitType, periods, totalDays, benefitPerDay, totalBenefit, reportedIncome, subjectNames, …}]}, …}` |
| `/dashboard/portal/api/allowance-planning` | days left and the last date to plan them | `{customerPlanningAllowed, allowancePlans:[{type:CHILD_LEAVE\|CHILD_ALLOWANCE\|…, child:{id,name}, unusedDays, lastPlannableDate, monthlyAmount, monthlyRate, period:{startOn,endOn}, subjects}]}` |
| `/familyallowance/portal/api/paternity-leave` | paternity leave | `{births:[{id, allowanceType, dateOfBirth, plannedDays, unplannedDays, planningAllowed, subjects}]}` |
| `/familyallowance/portal/api/paternity-leave/meta-info`, `…/planning-allowed` | limits, employers, accounts; a bare bool | `{maxDays, maxChildsAgeInMonths, employers, bankAccounts, …}` |
| `/isik/portal/api/persons/representations` | whom the person may act for | `{representations:[{customer:{id,code,name,type,naturalPerson,juridicalPerson}, selfRepresentation, types}], representers:[]}` |
| `/client-inquiry/portal/api/inbox?page&size` | messages from the board, titles only | `{unreadCount, items:[{id, subject, receivedAt, read}]}` |
| `/client-inquiry/portal/api/message-subjects` | subjects for a new inquiry | `[{id, domain, name:{et,en,ru}, description:{et,en,ru}}]` |
| `/document-management/portal/api/documents/incoming`, `…/other` (`?page&size`) | document lists | a page `{content, totalElements, …}`; element not measured |
| `/pension-seniority/portal/api/qualifying-periods/seniority-total` | pension seniority | `{years, months, days}` |
| `/pension-seniority/portal/api/qualifying-periods`, `…/queries`, `…/qualifying-period-documents` | its periods and open questions | arrays; element not measured |
| `/pension-application/portal/api/applicant/pension-data`, `…/can-apply`, `…/applications` | pension date, right to apply, applications | `{pensionDate, pensionGranted}`; a bare bool; an array, element not measured |
| `/funded-pension-payments/portal/api/benefit/visibility`, `…/list` | funded pension | a bare bool; an array, element not measured |
| `/disability-application/portal/api/applications`, `…/qualifications` | disability applications | an array, element not measured; `{qualifications:[{applicationCode, validUntil, …}], messages}` |
| `/maintenance-allowance/portal/api/alimony-reports`, `…/debtors`, `…/eligibility` | maintenance allowance | arrays, element not measured; `{eligible}` |
| `/technicalaid/portal/api/person/iso-limits` | limits of assistive devices | `{isos:[], justification:{code,text}}` |
| `/isik/portal/api/income-tax-exemptions-v2` | tax-free income used by the board | `[{type, amount, startDate, active}]` |
| `/isik/portal/api/income-report/eligibility`, `…/list` | income reports | `{eligible}`; an array, element not measured |
| `/isik/portal/api/contacts`, `/addresses`, `/bank-accounts-v2`, `/contact-info/person`, `/civil-registry-contacts`, `/civil-registry-addresses` | contact data and accounts the board keeps, and those of the population register | objects with the e-mail, mobile, address and account fields |

`status` of a benefit: `MAARATUD` granted, `PEATATUD` suspended, `LOPETATUD` ended (words from the page's code; `PEATATUD` was not seen).

### Did not answer

- `/notification/portal/api/inbox` → 200 with an empty body and no content type, with and without `language`. `person/contacts` there is the same.
- `/pension-seniority/portal/api/v2/qualifying-child-uses` → 404.
- Need arguments (400 or HTML without them): `receiver-transfer/pending-incoming` (`allowanceType`), `receiver-transfer/eligibility-check` (`birthId`, `allowanceType`), `child-leave-allowance-plan-meta-info` (`subjectId`), `subject-allowance-timeline-periods` and `planning-waiver` (`subjectId`, `type`), `birth-allowance-timeline-periods` (`birthId`, `type`).

### Not opened on purpose

The body of an inquiry, a document (`documents/incoming/{id}`, files) and an offer (`combined-offering/{id}`). Opening one may count as receiving it. It needs the owner's word first.

## Writes, from the page's code only (none was sent)

| What | Request | Body |
|---|---|---|
| Send an inquiry | `POST /client-inquiry/portal/api/inbox/new` | multipart: `message` = JSON `{content, domain, subjectId, subject}`, files as `message.files` |
| Reply to an inquiry | `POST /client-inquiry/portal/api/inbox/{id}/reply` | multipart: `reply` = JSON `{content}`, files as `reply.files` |
| Plan a leave or benefit period | `POST /parental-benefit/portal/api/allowances` | `{period:{startOn,endOn}, allowanceType, receiverId, receiverIban, subjectId, employers:[{registryCode,name,email}]}`; the board writes to the employers |
| Several periods at once | `POST …/allowances/multi-period-allowances` | not read yet |
| Withdraw a planned period | `POST …/allowances/{id}/revoke` | `{}` |
| Plan a paternity leave | `POST /familyallowance/portal/api/paternity-leave/new`, or `…/{id}/confirm` | not read yet |
| Withdraw a paternity leave period | `DELETE …/paternity-leave/periods/{id}?notifyEmployers=bool` | none |
| Answer an offer of benefits | `POST /pakkumus/portal/api/combined-offering` | multipart: `combinedOfferingResponse` = JSON `{id, taxFreeIncome, additionalDetails, bankAccount, offerings:[{id, decision}], employers…}` |
| Take over or refuse a transfer of the right to a benefit | `POST …/receiver-transfer/accept`, `…/refuse` | `{initiatingParentId, otherParentId, birthId, allowanceType}` |
| Tax-free income | `POST …/income-tax-exemptions-v2` | not read yet |
| Contacts, address | `PUT /isik/portal/api/contacts`, `…/addresses` | `{email:{value}, mobile:{countryCode,value}}` |
| Bank account | `PUT` on the bank account resource | an account of another person needs a digital signature |

The response shapes, the error answers and what the board does after each request are not known.

The exact path of the inbox writes is `resourceUrl + "/new"` and `"/{id}/reply"` in the code; that `resourceUrl` is `…/inbox` is an inference to confirm.

## Everything the pages can request

### `/benefit`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/benefit/portal/api/benefits` | loadBenefits |
| GET | `/benefit/portal/api/benefits/filter-options` | getPersonBenefitsFilterOptions |
| GET | `/benefit/portal/api/benefits/filter-options/pensions/types` | getPersonBenefitsFilterTypes |
| GET | `/benefit/portal/api/benefits/{id}` | getBenefitById |

### `/client-inquiry`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/client-inquiry/portal/api/inbox` | fetchInbox |
| GET | `/client-inquiry/portal/api/inbox/{id}/attachments/{id}/download` | downloadAttachment |
| GET | `/client-inquiry/portal/api/message-subjects` | getSubjects |
| GET | `/client-inquiry/portal/api/person/contacts` | getEmail |
| GET | `/client-inquiry/portal/api/person/contacts?filter=RR` | getPopulationRegistryEmails |
| GET | `/client-inquiry/portal/api/system-notifications` | getAllCustomerNoticesMap |
| POST | `/client-inquiry/portal/api/inbox/mark-all-as-read` | markAllAsRead |
| PUT | `/client-inquiry/portal/api/person/contacts` | saveEmail |

### `/dashboard`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/dashboard/portal/api/allowance-planning` |  |
| GET | `/dashboard/portal/api/banners` | getBanner |

### `/disability-application`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/disability-application/portal/api/application/{id}/files` | getAllFilesByApplicationId |
| GET | `/disability-application/portal/api/application/{id}/files/{id}/download` | downloadFile |
| GET | `/disability-application/portal/api/applications` | getApplications |
| GET | `/disability-application/portal/api/applications/draft/{id}` | getDraftApplication |
| GET | `/disability-application/portal/api/applications/max-medical-visit-amount` | getMaxMedicalVisitAmount |
| GET | `/disability-application/portal/api/qualifications` | getQualifications |
| GET | `/disability-application/portal/api/qualifications/{id}` | getApplicantQualifications |
| POST | `/disability-application/portal/api/application/{id}/files` | uploadApplicationFile |
| POST | `/disability-application/portal/api/applications` | updateApplication |
| POST | `/disability-application/portal/api/applications/cancel/{id}` | cancelApplication |
| POST | `/disability-application/portal/api/applications/draft/{id}` | createDraftApplication |
| POST | `/disability-application/portal/api/applications/printout` | getDraftApplicationPrintout |
| POST | `/disability-application/portal/api/applications/submit` | submitApplication |
| POST | `/disability-application/portal/api/applications/{id}/give-consent` | submitApplicationConsent |
| DELETE | `/disability-application/portal/api/application/{id}/files/{id}` | deleteApplicationFile |
| DELETE | `/disability-application/portal/api/applications/{id}` | deleteApplication |

### `/document-management`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/document-management/portal/api/document/file[/signed]/{id}` | getDocumentFile |
| GET | `/document-management/portal/api/documents/incoming` | getIncomingDocuments |
| GET | `/document-management/portal/api/documents/incoming/{id}` | getIncomingDocumentDetails |
| GET | `/document-management/portal/api/documents/other` | getOtherDocuments |
| GET | `/document-management/portal/api/documents/other/{id}` | getOtherDocumentDetails |
| GET | `/document-management/portal/api/documents/{id}/zippedfiles` | getAllDocumentFiles |

### `/familyallowance`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/familyallowance/portal/api/income-tax-exemption-terms` | getAll |
| GET | `/familyallowance/portal/api/income-tax-exemptions-v2` | getAll |
| GET | `/familyallowance/portal/api/paternity-leave` | fetchPlans |
| GET | `/familyallowance/portal/api/paternity-leave/banner-allowed` | isPaternityLeavePlanningBannerAllowed |
| GET | `/familyallowance/portal/api/paternity-leave/employers` | fetchEmployers |
| GET | `/familyallowance/portal/api/paternity-leave/expected-date-of-birth-for-submit` | expectedDateOfBirthForSubmit |
| GET | `/familyallowance/portal/api/paternity-leave/meta-info` | fetchMetaInfo |
| GET | `/familyallowance/portal/api/paternity-leave/offering/{id}` | fetchBirthByOfferingId |
| GET | `/familyallowance/portal/api/paternity-leave/planning-allowed` | isPaternityLeavePlanningAllowed |
| GET | `/familyallowance/portal/api/paternity-leave/{id}` | fetchBirth |
| GET | `/familyallowance/portal/api/paternity-leave/{id}/confirmation-info` | fetchConfirmationInfo |
| POST | `/familyallowance/portal/api/income-tax-exemptions-v2` | create |
| DELETE | `/familyallowance/portal/api/paternity-leave/periods/{id}` | cancelPeriod |

### `/funded-pension-payments`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/funded-pension-payments/portal/api/benefit/list` | getFundedPensionPayments |
| GET | `/funded-pension-payments/portal/api/benefit/visibility` | getVisibility |
| GET | `/funded-pension-payments/portal/api/benefit/{id}` | getFundedPensionPayment |

### `/isik`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/isik/portal/api/addresses` | getAddresses |
| GET | `/isik/portal/api/bank-accounts-v2` | getBankAccount |
| GET | `/isik/portal/api/civil-registry-addresses` | getPopulationRegistryAddresses |
| GET | `/isik/portal/api/civil-registry-contacts` | getPopulationRegistryContacts |
| GET | `/isik/portal/api/contact-info/person` | getContactInfoPerson |
| GET | `/isik/portal/api/contacts` | getContacts |
| GET | `/isik/portal/api/income-report/attachment/{id}/download` | downloadAttachment |
| GET | `/isik/portal/api/income-report/eligibility` | getEligibility |
| GET | `/isik/portal/api/income-report/list` | getList |
| GET | `/isik/portal/api/income-report/payout-active-months` | getPayoutNoticeActiveMonths |
| GET | `/isik/portal/api/income-tax-exemption-terms` | getAll |
| GET | `/isik/portal/api/income-tax-exemptions-v2` | getAll |
| GET | `/isik/portal/api/persons/representations` | getPersonAssociations |
| GET | `/isik/portal/api/representative/addresses` | getRepresentativeAddresses |
| POST | `/isik/portal/api/bank-accounts/validate` | validateBankAccountForPortal |
| POST | `/isik/portal/api/income-report` | saveReport |
| POST | `/isik/portal/api/income-tax-exemptions-v2` | create |
| POST | `/isik/portal/api/persons/find-or-create-person/{id}` | findOrCreatePerson |
| PUT | `/isik/portal/api/addresses` | saveAddress |
| PUT | `/isik/portal/api/addresses/{id}/invalidate` | invalidatePersonAddress |
| PUT | `/isik/portal/api/contact-info/person/preferred-language` | savePreferredLanguage |
| PUT | `/isik/portal/api/contacts` | saveContacts |
| DELETE | `/isik/portal/api/income-report/{id}` | deleteReport |

### `/maintenance-allowance`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/maintenance-allowance/portal/api/alimony-reports` | getAlimonyReports |
| GET | `/maintenance-allowance/portal/api/alimony-reports/debtors` | getDebtors |
| GET | `/maintenance-allowance/portal/api/alimony-reports/eligibility` | getEligibility |
| GET | `/maintenance-allowance/portal/api/alimony-reports/reported-months` | getReportedMonths |
| POST | `/maintenance-allowance/portal/api/alimony-reports` | createAlimonyReport |

### `/notification`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/notification/portal/api/inbox` | fetchNotifications |
| GET | `/notification/portal/api/inbox/{id}/attachments/{id}/download` | downloadAttachment |
| GET | `/notification/portal/api/message-subjects` | getSubjects |
| GET | `/notification/portal/api/person/contacts` | getEmail |
| GET | `/notification/portal/api/person/contacts?filter=RR` | getPopulationRegistryEmails |
| GET | `/notification/portal/api/system-notifications` | getAllCustomerNoticesMap |
| POST | `/notification/portal/api/inbox/mark-all-as-read` | markAllAsRead |
| PUT | `/notification/portal/api/person/contacts` | saveEmail |

### `/pakkumus`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/pakkumus/portal/api/combined-offering/{id}` | getCombinedOffering |
| GET | `/pakkumus/portal/api/combined-offering/{id}/attachments/{id}` | downloadAttachment |
| GET | `/pakkumus/portal/api/income-tax-exemption-terms` | getAll |
| GET | `/pakkumus/portal/api/income-tax-exemptions-v2` | getAll |
| GET | `/pakkumus/portal/api/paternity-leave/{id}/details` | fetchDetails |
| POST | `/pakkumus/portal/api/combined-offering` | confirmCombinedOffering |
| POST | `/pakkumus/portal/api/income-tax-exemptions-v2` | create |
| POST | `/pakkumus/portal/api/maternal-benefit/{id}` | updateOfferingAllowance |

### `/parental-benefit`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/parental-benefit/portal/api/allowance-estimation/{id}/base-data/{id}` | fetchBaseData |
| GET | `/parental-benefit/portal/api/allowance-estimation/{id}/calculation-information` | getEstimation |
| GET | `/parental-benefit/portal/api/allowances/allowance-creation-bank-accounts` | getCreationBankAccounts |
| GET | `/parental-benefit/portal/api/allowances/allowance-creation-employers` | getCreationEmployers |
| GET | `/parental-benefit/portal/api/allowances/birth-allowance-other-parent-timeline-periods` | getBirthAllowanceOtherParentTimelinePeriods |
| GET | `/parental-benefit/portal/api/allowances/birth-allowance-timeline-periods` | getBirthAllowanceTimelinePeriods |
| GET | `/parental-benefit/portal/api/allowances/child-leave-allowance-plan-meta-info` | getChildLeaveAllowancePlanMetaInfo |
| GET | `/parental-benefit/portal/api/allowances/disabled-child-leave-allowance-plan-meta-info` | getDisabledChildLeaveAllowancePlanMetaInfo |
| GET | `/parental-benefit/portal/api/allowances/payable-plan-allowance-plan-meta-info` | getPayablePlanAllowancePlanMetaInfo |
| GET | `/parental-benefit/portal/api/allowances/planning-waiver` | getAllowanceWaiverDetails |
| GET | `/parental-benefit/portal/api/allowances/subject-allowance-timeline-periods` | getSubjectAllowanceTimelinePeriods |
| GET | `/parental-benefit/portal/api/allowances/{id}/bank-account` | getBankAccount |
| GET | `/parental-benefit/portal/api/income-tax-exemption-terms` | getAll |
| GET | `/parental-benefit/portal/api/income-tax-exemptions-v2` | getAll |
| GET | `/parental-benefit/portal/api/payout-notice/all` | getPayoutNotices |
| GET | `/parental-benefit/portal/api/payout-notice/{id}` | getPayoutNoticeDetailsById |
| GET | `/parental-benefit/portal/api/receiver-transfer/eligibility-check` | checkEligibility |
| GET | `/parental-benefit/portal/api/receiver-transfer/pending-incoming` | getPendingIncoming |
| POST | `/parental-benefit/portal/api/allowance-estimation/{id}/estimate` | estimate |
| POST | `/parental-benefit/portal/api/allowances` | submitPlan |
| POST | `/parental-benefit/portal/api/allowances/multi-period-allowances` | submitMultiplePeriodsPlan |
| POST | `/parental-benefit/portal/api/allowances/process-draft-allowance` | processDraftAllowance |
| POST | `/parental-benefit/portal/api/allowances/simultaneous-shared-allowances` | submitSimultaneousAllowance |
| POST | `/parental-benefit/portal/api/allowances/simultaneous-shared-allowances/{id}/archive` | archiveSimultaneousAllowance |
| POST | `/parental-benefit/portal/api/allowances/simultaneous-shared-allowances/{id}/revoke` | revokeSimultaneousAllowance |
| POST | `/parental-benefit/portal/api/allowances/{id}/archive` | archiveAllowance |
| POST | `/parental-benefit/portal/api/allowances/{id}/grant-entitlement-based` | grantEntitlementBasedAllowance |
| POST | `/parental-benefit/portal/api/allowances/{id}/grant-manual` | grantManualAllowance |
| POST | `/parental-benefit/portal/api/allowances/{id}/planned-periods` | submitPayablePlanPeriod |
| POST | `/parental-benefit/portal/api/allowances/{id}/planned-periods/{id}` | modifyAllowancePeriod |
| POST | `/parental-benefit/portal/api/allowances/{id}/planned-periods/{id}/revoke` | revokeAllowancePeriod |
| POST | `/parental-benefit/portal/api/allowances/{id}/revoke` | revokeAllowance |
| POST | `/parental-benefit/portal/api/income-tax-exemptions-v2` | create |
| POST | `/parental-benefit/portal/api/receiver-transfer` | createReceiverTransfer |
| POST | `/parental-benefit/portal/api/receiver-transfer/accept` | acceptReceiverTransfer |
| POST | `/parental-benefit/portal/api/receiver-transfer/refuse` | refuseReceiverTransfer |
| PUT | `/parental-benefit/portal/api/allowances/planning-waiver` | saveAllowanceWaiver |

### `/pension-application`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/pension-application/portal/api/applicant/can-apply` | canApply |
| GET | `/pension-application/portal/api/applicant/pension-data` | getApplicantPensionData |
| GET | `/pension-application/portal/api/applications` | getApplications |
| GET | `/pension-application/portal/api/applications/{id}` | getApplication |
| GET | `/pension-application/portal/api/applications/{id}/children` | getAddedChildren |
| GET | `/pension-application/portal/api/applications/{id}/document/file/download` | downloadDocumentFile |
| GET | `/pension-application/portal/api/income-tax-exemption` | getIncomeTaxExemption |
| GET | `/pension-application/portal/api/positions` | getPositions |
| POST | `/pension-application/portal/api/applications/create-draft` | createApplicationDraft |
| POST | `/pension-application/portal/api/applications/{id}/children` | createChild |
| POST | `/pension-application/portal/api/applications/{id}/submit` | submitApplication |
| PATCH | `/pension-application/portal/api/applications/{id}` | patchApplication |
| PATCH | `/pension-application/portal/api/applications/{id}/{step}` | patchApplicationStep |
| PATCH | `/pension-application/portal/api/children/{id}` | updateChild |
| DELETE | `/pension-application/portal/api/applications/{id}` | deleteApplication |
| DELETE | `/pension-application/portal/api/children/{id}` | deleteChild |

### `/pension-seniority`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/pension-seniority/portal/api/draft-period-documents` | getPersonNotSubmittedQualifyingPeriodDocuments |
| GET | `/pension-seniority/portal/api/draft-period-documents/{id}` | getNotSubmittedDocumentById |
| GET | `/pension-seniority/portal/api/draft-period-documents/{id}/files/{id}` | getNotSubmittedDocumentFileContent |
| GET | `/pension-seniority/portal/api/general-period-types` | getGeneralPeriodTypes |
| GET | `/pension-seniority/portal/api/person/default-contact-information` | getPersonDefaultContactInformation |
| GET | `/pension-seniority/portal/api/qualifying-child-period-documents` | getPersonChildUseAgreementDocuments |
| GET | `/pension-seniority/portal/api/qualifying-child-uses` | getPersonChildren |
| GET | `/pension-seniority/portal/api/qualifying-period-documents` | getPersonQualifyingPeriodDocuments |
| GET | `/pension-seniority/portal/api/qualifying-periods` | getPersonQualifyingPeriods |
| GET | `/pension-seniority/portal/api/qualifying-periods/seniority-total` | getPensionSeniorityTotal |
| GET | `/pension-seniority/portal/api/queries` | getPersonQueries |
| GET | `/pension-seniority/portal/api/queries/{id}` | getQuery |
| GET | `/pension-seniority/portal/api/v2/qualifying-child-uses` | getPersonChildrenV2 |
| POST | `/pension-seniority/portal/api/draft-period-documents/save-draft` | saveNotSubmittedDocument |
| POST | `/pension-seniority/portal/api/draft-period-documents/submit` | submitNotSubmittedDocument |
| POST | `/pension-seniority/portal/api/qualifying-child-period-documents` | uploadChildUseAgreementFiles, uploadChildUseConsentDocument |
| POST | `/pension-seniority/portal/api/qualifying-child-uses/child-care-period` | addChildCarePeriod |
| POST | `/pension-seniority/portal/api/qualifying-child-uses/child-care-periods/confirm?childId={id}` | saveQualifyingChildUses |
| POST | `/pension-seniority/portal/api/qualifying-child-uses/child-raising-period` | addChildRaisingPeriod |
| POST | `/pension-seniority/portal/api/qualifying-child-uses/submit` | submitChildrenQualifyingChildUses |
| POST | `/pension-seniority/portal/api/queries` | save |
| POST | `/pension-seniority/portal/api/queries/send` | send |
| POST | `/pension-seniority/portal/api/unoccupied-periods` | createUnoccupiedPeriod |
| PATCH | `/pension-seniority/portal/api/qualifying-child-uses/child-care-period/{id}` | editChildCarePeriod |
| PATCH | `/pension-seniority/portal/api/qualifying-child-uses/child-raising-period/{id}` | editChildRaisingPeriod |
| DELETE | `/pension-seniority/portal/api/draft-period-documents/{id}` | deleteDraftPeriodDocumentWithPeriods |
| DELETE | `/pension-seniority/portal/api/draft-period-documents/{id}/files/{id}` | deleteNotSubmittedDocumentFile |
| DELETE | `/pension-seniority/portal/api/draft-period-documents/{id}/periods/{id}` | deleteNotSubmittedDocumentPeriod |
| DELETE | `/pension-seniority/portal/api/qualifying-child-uses/child-care-periods/delete?childId={id}` | deleteChildCarePeriods |
| DELETE | `/pension-seniority/portal/api/qualifying-child-uses/{id}` | deleteQualifyingChildUse |
| DELETE | `/pension-seniority/portal/api/queries/item/{id}` | deleteQueryItem |
| DELETE | `/pension-seniority/portal/api/queries/{id}` | deleteQuery |

### `/technicalaid`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/technicalaid/portal/api/person/iso-limits` | loadTechnicalAids |
| GET | `/technicalaid/portal/api/person/iso-limits/{id}` | getPersonIsoLimitDetails |
