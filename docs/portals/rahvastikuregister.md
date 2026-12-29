# Request map: Rahvastikuregister

Portal: `https://www.rahvastikuregister.ee`. Measured on 2026-12-28 with the owner's login through a throwaway build, GET requests only, plus the page's own session renewal. The full table at the end comes from the public code of the pages; a request that is only there was **not called**.

## Session

- Login: `/oauth2/authorization/oidc?ui_locales=et` → GovSSO → the usual TARA page. **The core cannot do it today**: TARA puts a large logo of this portal into its page, so the answer of `/auth/sid/qr-code/init` is about 100 KB, over the 64 KiB limit of the login runtime.
- The landing is `/auth?TabId=…`. The page keeps this value and sends it in the header `tabId` with every request, plus `currentLanguage: et`. Both headers are outside the core's allowlist.
- Cookie: `__Host-sessionHandle` (path `/`).
- `GET /api/account` → `{code, id, login, firstName, lastName, authorities:[role], …}`. 401 without a session.
- `POST /jwt/applyrefreshtoken` with an empty body → 200 `true` extends the session. The page sends it every 9 minutes; every 8 minutes was measured: the session was still alive after 23 minutes, when the test ended. The total limit is not measured. A session that was not extended died sooner.
- The header `tabId` is **required**: after a restart that kept the cookie and lost the value, `/api/account` answered 401 and the renewal answered 200 `false`. So the value belongs to the saved session, must survive a restart of the daemon, and is a secret like the cookie.

### The register may demand a data check first

With the role `ROLE_DATAUPDATEREQUIRED` the register answers 403 to nearly everything (`/api/account`, `/api/feature`, `/api/personaldata/applicant-people` and `/api/personaldata/contactstatdata` still answer). The person must check and save their data on the portal; after a new login the role is `ROLE_USER`. Saving is a write to a state register, so the broker does not do it: a tool must recognise the role and say plainly what to do and where. Other roles in the code: `ROLE_LIMITED_USER`, `ROLE_EIDAS_USER`, `ROLE_DISABLED_USER`.

## Measured reads

| Request | What it gives | Shape |
|---|---|---|
| `/api/personaldata/applicant-people` | the person and the children they may read | `[{code, firstName, lastName, fullName, role, valid}]`; roles `R0` self, `R1` mother, `R2` father, `R4` child, `R5` ward, `R6` guardian |
| `/api/personaldata/data/{code}` | everything about one person; works for a child too | `{mainData, address, formerResidences, documents:[{number, type, startDate, endDate, issuingAuthority}], children, parents, spouses, formerSpouses, otherNames, custodies, placeOfStay, contactStatDTO, …}`; about 400 KB and 8 s, most of it classifiers |
| `/api/property/all` | the person's properties and who is registered there | `{properties:[{address, adsOid, code, number, registryCode, validity, residents:{residents:[{firstName, lastName, code, residenceStartDate, personStatus, entryStatus}]}, residentsListPdf:{name, content (base64)}}]}` |
| `/api/application/all` | applications, and those waiting for the person's consent | `{applications:[{applicationId, applicationNr, applicationType, applicationStatus, applicationInfo, submitDate, lastUpdate, applicant, deletable, …}], applicationsWaitingForApproval:[], documentApplications:[]}`; **6 to 22 s** |
| `/api/application/residence/{id}` | one residence application | `{address, applicant, applicationStatus, authority, cancelDate, hasSigned, peopleRequiringApproval:[…]}` |
| `/api/notifications/get?page&pageSize&filter` | notices with their text; pages start at 1, the filter `OnNagemata()` gives the unread | `{total, teavitamised:[{id, kuupaev, nagemiseKuupaev, pealkiri, sisu, teavitusId}]}` |
| `/api/access-restriction/all` | bans on using the data for advertising and research | `{advertPersonRestrictions:{type, restrictions:[{code, startDate, endDate, unlimited}]}, researchPersonRestrictions:{…}}` |
| `/api/data-tracker` | who looked at the data in this register | `{usageList:[{logTime, receiver, action}]}` |
| `/api/person/contacts` | contacts | `{personContacts:[{contactType, contactText, contactStart}]}` |
| `/api/elections/votingData` | right to vote | `{hasVotingRight, person}` |
| `/api/authorities/localAuthorities`, `/api/feature`, `/api/status`, `/api/fees/feeChangesDate` | service data | not useful for a tool |

`/api/elections` answered 502. `/api/application/{type}/{id}` with the type of another application answers 400 or 500: the type must match.

- `applicationType`: `A01` residence registration, `A02` residence termination, `A04` certificate, `A05` birth, `A06` name, `A10` marriage, `A11` extract, `A12` divorce, `A14` name change. In the path: `residence`, `residence-termination`, `certificate-request`, `family`, `name`, `marriage`, `extract-issuance`, `divorce`, `name-change`.
- `applicationStatus`: `1` on hold, `2` incomplete, `3` signing, `5` cancelled, `6` in review, `7` finished, `8` returned.

In the table `loe` means read and `lae` means save.

## Writes, from the page's code

Only the advertising ban was sent live, once, on 2026-12-29; the rest was never sent. No digital signature was found in the page's code: the login is what confirms.

Measured with that ban (no end, for the owner): the portal accepted it without a signature, and the list read again showed `unlimited: true` and `startDate` as the same day at midnight, without a zone. The other people's rows were sent with `startDate` filled and `endDate: ""`, as the page does; read again, they were unchanged and their `startDate` was still null. Lifting a ban is not measured.

| What | Request | Body |
|---|---|---|
| Consent to an application of another person (for example a registration at the owner's address) | `PUT /api/application/{type}/confirm/{id}` | the options object, no data |
| Refuse it | `DELETE /api/application/{type}/cancel/{id}` | none |
| Delete an unfinished application | `DELETE /api/application/{type}/delete/{id}` | none |
| Ban or allow the use of data for advertising or research | `POST /api/access-restriction/lae` | the whole list object of `/api/access-restriction/all` with changed `startDate`, `endDate`, `unlimited`; to lift a ban, `endDate` is the server's `currentDate` and `unlimited` is false |
| Mark a notice as read | `POST /api/notifications/markNotification/{id}` | none |
| Register a residence | `POST /api/residence/lae/aadress` → `people` → `agreements` (multipart, files) → `confirmation` | each step returns `applicationId`; the last one submits |
| End a residence of others at the owner's property | `POST /api/property/lae/…`, four steps | not read yet |
| Order a certificate or an extract | `POST /api/certificate/lae/step1…`, `/api/extract-issuance/lae/step2…` | some cost money |
| Contacts and statistics | `POST /api/personaldata/contactstatdata` | the whole object |

Marriage, divorce, birth and name change exist too; they are not candidates for a tool.

## Everything the pages can request

### `access-restriction`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/access-restriction/all` | getAllRestrictions |
| POST | `/api/access-restriction/lae` | saveRestrictions |

### `account`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/account` | get |
| POST | `/api/account` | save |

### `address`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/address/search` | search |
| GET | `/api/address/search/adsoid/{id}` | searchByAdsOid |

### `application`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/application/all` | getAllApplications |
| GET | `/api/application/birth/pdf/download/{id}` | getBirthPdfFinal |
| GET | `/api/application/certificate/pdf/download/{id}` | getCertificatePdfFinal |
| GET | `/api/application/certificate/pdf/preview/{id}` | getCertificatePdfPreview |
| GET | `/api/application/divorce/pdf/download/{id}` | getDivorcePdfFinal |
| GET | `/api/application/extract-issuance/pdf/download/{id}` | getExtractIssuancePdfFinal |
| GET | `/api/application/extract-issuance/pdf/preview/{id}` | getExtractIssuancePdfPreview |
| GET | `/api/application/family/validate` | validateBirthRegistration |
| GET | `/api/application/marriage/validate` | checkRightToSubmitApplication |
| GET | `/api/application/name-change/isAutomated/{id}` | isApplicationInAutomation |
| GET | `/api/application/name-change/pdf/download/{id}` | getNameChangePdfFinal |
| GET | `/api/application/name-change/{id}` | getApplication, getApplicationWithHiddenLoader |
| GET | `/api/application/residence-termination/validate` | validateResidenceTermination |
| GET | `/api/application/residence/validate` | validateResidenceRegistration |
| GET | `/api/application/{type}/{id}` | getByIdAndType |
| POST | `/api/application/divorce/create` | createEApplicationForDivorce |
| POST | `/api/application/name` | sendName |
| POST | `/api/application/name-change/approval` | approval |
| POST | `/api/application/name-statistics` | searchName |
| PUT | `/api/application/{type}/confirm/{id}` | confirmApplication |
| DELETE | `/api/application/{type}/cancel/{id}` | cancelApplication |
| DELETE | `/api/application/{type}/delete/{id}` | deleteApplication |

### `authorities`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/authorities/foreignAuthorities` | getForeignAuthorities |
| GET | `/api/authorities/localAuthorities` | getLocalAuthorities |
| GET | `/api/authorities/localAuthoritiesExceptResidenceBased/{id}` | getLocalAuthoritiesExceptResidenceBased |
| GET | `/api/authorities/nameChangeAuthorities` | getNameChangeLocalAuthorities |
| GET | `/api/authorities/nameChangeLocalAuthority/{id}` | getNameChangeLocalAuthority |
| GET | `/api/authorities/residenceAuthority/{id}` | getResidenceAuthority |
| GET | `/api/authorities/residenceBasedAuthorities/{id}` | getResidenceBasedAuthorities |

### `birth`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/birth/loe/step2/{id}` | getStep2 |
| GET | `/api/birth/loe/step3/{id}` | getStep3 |
| GET | `/api/birth/loe/step4/{id}` | getStep4 |
| GET | `/api/birth/loe/step5/{id}` | getStep5 |
| POST | `/api/birth/lae/step1` | addStep1 |
| POST | `/api/birth/lae/step2` | addStep2 |
| POST | `/api/birth/lae/step3` | addStep3 |
| POST | `/api/birth/lae/step4` | addStep4 |
| POST | `/api/birth/lae/step5` | addStep5 |

### `bron`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/bron/getFreeDates/{id}/{id}` | getFreeDates |
| GET | `/api/bron/getFreeTimes/{id}` | getFreeTimes |
| GET | `/api/bron/preBook/{id}` | getPreBookedTime |
| POST | `/api/bron/book` | book |
| POST | `/api/bron/extend` | extend |
| POST | `/api/bron/preBook` | preBook |
| POST | `/api/bron/preconfirm` | preConfirm |
| DELETE | `/api/bron/delete/{id}?safe={id}` | delete |

### `certificate`

| Method | Path | In the page's code |
|---|---|---|
| POST | `/api/certificate/update/language` | updateCertificateRequestLanguage |

### `classifier-elems`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/classifier-elems` | findAll |
| GET | `/api/classifier-elems/code/{id}` | findAllByCode |

### `consent`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/consent/marriageConfirmation/{id}` | getConfirmationConsentStatus |
| GET | `/api/consent/{id}` | getConsentStatus |

### `data-tracker`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/data-tracker` | getUsage |

### `death`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/death` | getByNameAndBirthday, getByPersonCode |
| GET | `/api/death/download` | download |

### `divorce`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/divorce/loe/step2/{id}` | getStep2 |
| GET | `/api/divorce/loe/step3/{id}` | getStep3 |
| GET | `/api/divorce/loe/step4/{id}` | getStep4 |
| POST | `/api/divorce/cancontinue` | canContinue |
| POST | `/api/divorce/lae/step2` | addStep2 |
| POST | `/api/divorce/lae/step3` | addStep3 |
| POST | `/api/divorce/lae/step4` | addStep4 |
| POST | `/api/divorce/marriagedata` | getPersonalData |

### `e-application`

| Method | Path | In the page's code |
|---|---|---|
| POST | `/api/e-application` | createEApplication |

### `elections`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/elections` | getElections |
| GET | `/api/elections/votingData` | getVotingData |
| POST | `/api/elections/application` | sendVoterApplication |

### `extract-issuance`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/extract-issuance/loe/step3/{id}` | getExtractIssuanceStep3Data |
| GET | `/api/extract-issuance/loe/step4/{id}` | getExtractIssuanceStep4Data |
| POST | `/api/extract-issuance/update/language` | updateExtractIssuanceLanguage |

### `feature`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/feature` | loadFlags |

### `fees`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/fees/feeChangesDate` | getFeeChangesDate |
| GET | `/api/fees/{id}` | getFeeByName |

### `jwt`

| Method | Path | In the page's code |
|---|---|---|
| POST | `/jwt/applyrefreshtoken` | updateGovsso |
| POST | `/jwt/refreshrole` | refreshTokenRole |

### `logout`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/logout` | logout |

### `management`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/management/info` | getProfileInfo |

### `marriage`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/marriage/loe/step2/{id}` | getStep2 |
| GET | `/api/marriage/loe/step3/{id}` | getStep3 |
| GET | `/api/marriage/loe/step4/{id}` | getStep4 |
| GET | `/api/marriage/loe/step5/{id}` | getStep5 |
| POST | `/api/marriage/lae/step1` | addStep1 |
| POST | `/api/marriage/lae/step2` | addStep2 |
| POST | `/api/marriage/lae/step3` | addStep3 |
| POST | `/api/marriage/lae/step4` | addStep4 |
| POST | `/api/marriage/lae/step5` | addStep5 |
| POST | `/api/marriage/partner-data` | savePartnerData |

### `name-change`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/name-change/loe/step2/{id}` | getStep2 |
| GET | `/api/name-change/loe/step3/{id}` | getStep3 |
| GET | `/api/name-change/loe/step4/{id}` | getStep4 |
| GET | `/api/name-change/loe/step5/{id}` | getStep5 |
| GET | `/api/name-change/validate` | validateApplicationCreation |
| POST | `/api/name-change/lae/step1` | addStep1 |
| POST | `/api/name-change/lae/step2` | addStep2 |
| POST | `/api/name-change/lae/step3` | addStep3 |
| POST | `/api/name-change/lae/step4` | addStep4 |
| POST | `/api/name-change/lae/step5` | addStep5 |

### `notifications`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/notifications/get` | getUserNotifications |
| POST | `/api/notifications/markNotification/{id}` | setNotificationAsRead |

### `person`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/person/child/unregistered/{id}` | getUnregisteredChild |
| GET | `/api/person/contacts` | getPersonContacts |
| GET | `/api/person/isEUCitizen/{id}` | isEUCitizen |
| POST | `/api/person/capable` | checkIfValidAndCapablePersonToAdd |
| POST | `/api/person/custody` | checkCustody |
| POST | `/api/person/exists` | checkExists |
| POST | `/api/person/existsalive` | checkExistsAlive |
| POST | `/api/person/existsalivecapable` | checkIfExistsAliveCapablePersonToAdd |
| POST | `/api/person/existsalivecapablenotapplicant` | checkIfExistsAliveCapableNotApplicantPersonToAdd |
| POST | `/api/person/guardian` | checkIfPersonExistsAndIsGuardianTo |
| POST | `/api/person/marriage/checkapproval` | checkApproval |
| POST | `/api/person/valid` | checkIfValidPersonToAdd |

### `personaldata`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/personaldata/applicant-people` | getApplicantPeople |
| GET | `/api/personaldata/contactstatdata` | getContactStatData |
| GET | `/api/personaldata/data/{id}` | getPersonalData |
| POST | `/api/personaldata/checkeducation` | checkEducation |
| POST | `/api/personaldata/contactstatdata` | saveContactStatData |
| POST | `/api/personaldata/data` | savePersonalData |

### `property`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/property/all` | getAllProperties |
| GET | `/api/property/loe/step1/{id}` | getResidenceDataStep1 |
| GET | `/api/property/loe/step2/{id}` | getResidenceDataStep2 |
| GET | `/api/property/loe/step3/{id}` | getResidenceDataStep3 |
| GET | `/api/property/loe/step4/{id}` | getResidenceDataStep4 |
| POST | `/api/property/lae/aadress` | addResidenceDataStep1 |
| POST | `/api/property/lae/confirmation` | addResidenceDataStep4 |
| POST | `/api/property/lae/owners` | addResidenceDataStep2 |
| POST | `/api/property/lae/residents` | addResidenceDataStep3 |

### `residence`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/residence/loe/step1/{id}` | getResidenceDataStep1 |
| GET | `/api/residence/loe/step2/{id}` | getResidenceDataStep2 |
| GET | `/api/residence/loe/step3/{id}` | getResidenceDataStep3 |
| GET | `/api/residence/loe/step4/{id}` | getResidenceDataStep5 |
| POST | `/api/residence/lae/aadress` | addResidenceDataStep1 |
| POST | `/api/residence/lae/agreements` | addResidenceDataStep3 |
| POST | `/api/residence/lae/confirmation` | addResidenceDataStep4 |
| POST | `/api/residence/lae/people` | addResidenceDataStep2 |
| DELETE | `/api/residence/lae/cancel/{id}` | cancelResidenceDataForm |

### `residence-agreement`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/residence-agreement/owners-count/{id}` | getOwnersCount |
| GET | `/api/residence-agreement/owners/{id}` | getOwners |

### `signatory-contacts`

| Method | Path | In the page's code |
|---|---|---|
| POST | `/api/signatory-contacts/save` | save |

### `status`

| Method | Path | In the page's code |
|---|---|---|
| GET | `/api/status` | loadManagedNotifications |

### `ticket`

| Method | Path | In the page's code |
|---|---|---|
| POST | `/api/ticket` | sendTicket |
